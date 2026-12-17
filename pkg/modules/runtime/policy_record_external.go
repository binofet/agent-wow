package modrt

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	moddisc "github.com/agent-wow/agent-wow/pkg/modules/discovery"
	"github.com/agent-wow/agent-wow/pkg/policyrecord"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/dynamicpb"
)

// Passive recording of bodies whose decisions are made outside the client.
//
// When recording is enabled (--policy-record / AGENT_WOW_POLICY_RECORD) and no
// Lua policy is attached, an out-of-process runner (dev/task-runtime) drives the
// body over the JSON-RPC port. Those bodies still need a training episode: the
// observation rows built from the runner's own reads, and every external action
// call with its result.
//
// This recording is strictly passive. It never changes, delays or refuses a call;
// every method here only queues a record and a full queue drops it. It never
// reads the game state a second time: an observation row is built from the very
// response the external read already produced, and an action record carries the
// response the action call already returned.
//
// A body with an attached policy records exactly as before (source
// "lua:<revision>"). When a policy attaches on a policy-less body, the external
// recording ends here and the normal policy recording takes over.

const (
	// externalHostResultBytes caps the recorded action result body the same way
	// hostCallParamBytes caps the params.
	externalHostResultBytes = hostCallParamBytes
	// externalOperationIDBytes caps a read operation id so a huge param cannot
	// inflate the record.
	externalOperationIDBytes = 256
)

// externalRecording is one policy-less body's recorder plus the episode state
// needed to turn external reads and action calls into rows and host records.
type externalRecording struct {
	mu        sync.Mutex
	opts      policyrecord.Options
	recorder  *policyrecord.Recorder
	body      string
	sessionID string
	encoder   *policyrecord.Encounter
	episode   string // current episode key: body-session-visit
	tick      uint64
	start     time.Time // episode start, for t_ms
	lastRow   time.Time // last row write, for the 250ms bound; zero before the first row
	rawSeq    uint64    // sequence counter for context-feed raw events
}

// activeExternalRecording returns the body's external recorder, creating it on
// the first external call. It returns nil when recording is off, when a policy
// is attached (the policy recorder owns recording then), while the manager is
// closing, or when the recorder could not be opened. The one-line "policy record
// enabled ... mode=external" log is written here, when external recording truly
// begins.
func (m *Manager) activeExternalRecording() *externalRecording {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.policyRecord == nil || m.policy != nil || m.closing || m.policyExternalFailed {
		return nil
	}
	if m.policyExternal != nil {
		return m.policyExternal
	}
	if m.session.Identity.CharacterGUID == 0 || m.dir == "" {
		return nil
	}
	body := strconv.FormatUint(m.session.Identity.CharacterGUID, 10)
	opts := *m.policyRecord
	opts.Logf = func(format string, args ...any) { m.logger.Warn(fmt.Sprintf(format, args...)) }
	recorder, err := policyrecord.Open(opts, body)
	if err != nil {
		m.policyExternalFailed = true
		m.logger.Warn("policy record disabled", "error", err)
		return nil
	}
	m.policyExternal = &externalRecording{opts: opts, recorder: recorder, body: body, sessionID: filepath.Base(m.dir)}
	m.logger.Info("policy record enabled", "root", opts.Root, "body", body, "raw", opts.Raw, "mode", "external")
	return m.policyExternal
}

// recordExternalCall is the single recording hook for a call that did not come
// from the attached policy (the !emitDefaults path of invokeMessage). It records
// observation reads as rows and other calls as host records. It is a no-op when
// external recording is not active.
func (m *Manager) recordExternalCall(method, effect string, params []byte, result proto.Message, types *dynamicpb.Types, callErr error) {
	ext := m.activeExternalRecording()
	if ext == nil {
		return
	}
	if effect == moddisc.EffectRead || effect == moddisc.EffectQuery {
		ext.recordRead(method, result, types, callErr)
		return
	}
	ext.recordAction(method, params, result, types, callErr)
}

// recordRead turns one external read into recording. The encounter observation
// feed produces a rate-limited observation row; any other read is a context feed
// that goes to a raw event when raw recording is on. The row is built from the
// response the read already returned; the game is never read again.
func (ext *externalRecording) recordRead(method string, result proto.Message, types *dynamicpb.Types, callErr error) {
	if callErr != nil || result == nil {
		return
	}
	observed, err := observationValue(result.ProtoReflect(), types)
	if err != nil {
		return
	}
	ext.mu.Lock()
	defer ext.mu.Unlock()
	if ext.recorder.Stopped() {
		return
	}
	if method == encounterObservationMethod {
		ext.observeRow(observed)
		return
	}
	if !ext.opts.Raw {
		return
	}
	// A context feed: keep it as a raw event so a replay has it, without
	// pretending it is an observation row.
	ext.rawSeq++
	if encoded, err := json.Marshal(map[string]any{"value": observed}); err == nil {
		ext.recorder.Write(policyrecord.RawEvent{Kind: "external_" + method, Seq: ext.rawSeq, Body: encoded})
	}
}

// observeRow writes one external observation row, at most one per
// policyObservationInterval. Reads inside that window are not recorded; the next
// due read builds its row from its own fresh response.
func (ext *externalRecording) observeRow(observed map[string]any) {
	now := time.Now()
	if !ext.lastRow.IsZero() && now.Sub(ext.lastRow) < policyObservationInterval {
		return
	}
	visit := externalVisit(observed)
	episode := ext.body + "-" + ext.sessionID + "-" + strconv.FormatUint(visit, 10)
	if episode != ext.episode {
		ext.beginEpisode(episode, visit, now)
	}
	ext.tick++
	tMs := now.Sub(ext.start).Milliseconds()
	observation, slots := ext.encoder.Observe(ext.tick, tMs, observed)
	for _, slot := range slots {
		ext.recorder.Write(slot)
	}
	// No action and no decision output: the external runner decided out of
	// process, so the row carries only the observation. encoder.Action with a nil
	// action is the canonical "no press, no movement change".
	action, _ := ext.encoder.Action(ext.tick, nil, observation.Self.Pos)
	row := &policyrecord.Row{T: "row", Tick: ext.tick, TMs: tMs, UnixMs: now.UnixMilli(),
		Source: "external", Obs: observation, Act: action}
	ext.recorder.Write(row)
	ext.lastRow = now
}

// beginEpisode closes the current episode (the recorder writes its end) and opens
// a new one for body-session-visit. A battleground entry or exit changes the
// visit and so closes the previous episode cleanly.
func (ext *externalRecording) beginEpisode(episode string, visit uint64, now time.Time) {
	unix := now.UnixMilli()
	ext.episode = episode
	ext.encoder = policyrecord.NewEncounter(policyrecord.DefaultUnitSlots)
	ext.start = now
	ext.recorder.Begin(policyrecord.Header{
		Episode: episode + "-" + strconv.FormatInt(unix, 10), BodyGUID: ext.body, SessionID: ext.sessionID,
		VisitID: strconv.FormatUint(visit, 10), Game: policyrecord.GameWotLK,
		TickMs: int(policyObservationInterval / time.Millisecond), StartedUnixMs: unix,
		Source: "external", Producer: "agent-wow/modrt", UnitSlots: policyrecord.DefaultUnitSlots,
	})
}

// recordAction writes one external action call as a host record: the method, the
// caller's own operation id when the params carry one, the params and the call's
// result body, each size-capped. A failed call records its error instead of a
// result.
func (ext *externalRecording) recordAction(method string, params []byte, result proto.Message, types *dynamicpb.Types, callErr error) {
	ext.mu.Lock()
	defer ext.mu.Unlock()
	if ext.recorder.Stopped() {
		return
	}
	call := policyrecord.HostCall{T: "host", Tick: ext.tick, Source: "external", Method: method}
	call.OperationID = operationIDFromParams(params)
	if len(params) <= hostCallParamBytes && json.Valid(params) {
		call.Params = append(json.RawMessage(nil), params...)
	}
	if callErr == nil && result != nil {
		if value, err := observationValue(result.ProtoReflect(), types); err == nil {
			if encoded, err := json.Marshal(value); err == nil && len(encoded) <= externalHostResultBytes {
				call.Result = encoded
			}
		}
	}
	if callErr != nil {
		call.Error = callErr.Error()
		if len(call.Error) > 512 {
			call.Error = call.Error[:512]
		}
	}
	ext.recorder.Write(call)
}

// close ends the open episode and stops the recorder. It is safe to call more
// than once; the recorder's Close is idempotent.
func (ext *externalRecording) close(reason string) {
	ext.mu.Lock()
	defer ext.mu.Unlock()
	if ext.recorder != nil {
		ext.recorder.Close(reason)
	}
}

// externalVisit reads the observation's visit id. The protojson form of a uint64
// is a decimal string. An unparseable or absent visit yields 0.
func externalVisit(observed map[string]any) uint64 {
	encoded, _ := observed["visitId"].(string)
	visit, err := strconv.ParseUint(encoded, 10, 64)
	if err != nil {
		return 0
	}
	return visit
}

// operationIDFromParams reads the caller's own operation id from the params,
// never generating one. The runner sends protojson field names, so operationId
// is checked first; operation_id, requestId and request_id are accepted as the
// same concept under their other spellings. The first non-empty string wins,
// capped so a huge param cannot inflate the record.
func operationIDFromParams(params []byte) string {
	if len(params) == 0 || params[0] != '{' {
		return ""
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(params, &object) != nil {
		return ""
	}
	for _, key := range []string{"operationId", "operation_id", "requestId", "request_id"} {
		raw, ok := object[key]
		if !ok {
			continue
		}
		var text string
		if json.Unmarshal(raw, &text) == nil && text != "" {
			if len(text) > externalOperationIDBytes {
				text = text[:externalOperationIDBytes]
			}
			return text
		}
	}
	return ""
}
