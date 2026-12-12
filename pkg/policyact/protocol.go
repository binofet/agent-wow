// Package policyact is the out-of-process policy socket: the harness sends
// the canonical observation of each tick and reads back a canonical action.
//
// The wire is newline-delimited JSON over a Unix or loopback TCP socket, one
// connection per body. The harness is the client so that a policy process can
// serve many bodies and be restarted without touching a character session.
//
//	harness -> policy  {"t":"hello","protocol":"policy-act-v1",…}
//	policy  -> harness {"t":"ready","source":"nn:<checkpoint>"}
//	harness -> policy  {"t":"obs","episode":"…","tick":812,"obs":{…}}
//	policy  -> harness {"t":"act","tick":812,"act":{…}}      act null = abstain
//
// A reply that names a tick other than the newest observation is late and is
// never executed.
package policyact

import (
	"encoding/json"

	"github.com/agent-wow/agent-wow/pkg/policyrecord"
)

const Protocol = "policy-act-v1"

const (
	ModeShadow  = "shadow"  // the reply is recorded and never sent to the game
	ModeControl = "control" // the reply is executed; Lua's decision is the fallback
)

// Hello opens a connection.
type Hello struct {
	T             string `json:"t"`
	Protocol      string `json:"protocol"`
	SchemaVersion int    `json:"schema_version"`
	Game          string `json:"game"`
	BodyGUID      string `json:"body_guid"`
	Mode          string `json:"mode"`
	TickMs        int    `json:"tick_ms"`
	DeadlineMs    int    `json:"deadline_ms"`
}

// Ready is the policy's answer to Hello. Source labels its rows.
type Ready struct {
	T      string `json:"t"`
	Source string `json:"source"`
}

// Obs is one tick's observation.
type Obs struct {
	T       string                    `json:"t"`
	Episode string                    `json:"episode"`
	Tick    uint64                    `json:"tick"`
	Obs     *policyrecord.Observation `json:"obs"`
}

// Act is the policy's action for one tick. A null Act abstains: the harness
// uses its fallback. State is an opaque blob kept with the record.
type Act struct {
	T     string               `json:"t"`
	Tick  uint64               `json:"tick"`
	Act   *policyrecord.Action `json:"act"`
	State json.RawMessage      `json:"state,omitempty"`
}
