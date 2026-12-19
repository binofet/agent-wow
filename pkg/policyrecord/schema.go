// Package policyrecord defines the canonical policy observation, action and
// training-row records in docs/policy-interface.md, converts the harness's
// encounter observation and Lua action into them, and reads and writes the
// rolling on-disk recording. It records; it never decides or alters a press.
package policyrecord

import "encoding/json"

const (
	Format        = "policy-rows-v1"
	SchemaVersion = 1
	GameWotLK     = "wow-wotlk-12340"
	// DefaultUnitSlots bounds the episode unit table, including slot 0.
	DefaultUnitSlots = 128
	// SlotReleaseMs is how long a unit stays absent before its slot is freed.
	SlotReleaseMs = 30_000
	// MaxStateBytes bounds the optional per-tick internal-state blob.
	MaxStateBytes = 64 << 10
)

// Header is the first record of every segment.
type Header struct {
	T             string `json:"t"`
	Format        string `json:"format"`
	SchemaVersion int    `json:"schema_version"`
	Episode       string `json:"episode"`
	BodyGUID      string `json:"body_guid"`
	SessionID     string `json:"session_id,omitempty"`
	VisitID       string `json:"visit_id,omitempty"`
	Game          string `json:"game"`
	TickMs        int    `json:"tick_ms"`
	StartedUnixMs int64  `json:"started_unix_ms"`
	Segment       int    `json:"segment"`
	Source        string `json:"source,omitempty"`
	Producer      string `json:"producer"`
	ObserverGUID  string `json:"observer_guid,omitempty"`
	UnitSlots     int    `json:"unit_slots"`
	Raw           bool   `json:"raw"`
}

// SlotRecord logs one change to an episode slot table. Replaying these in
// file order gives the exact slot to GUID (or spell ID) map at every tick.
type SlotRecord struct {
	T     string `json:"t"`
	Tick  uint64 `json:"tick"`
	Table string `json:"table"` // unit | spell
	Op    string `json:"op"`    // assign | release
	Slot  int    `json:"slot"`
	GUID  string `json:"guid,omitempty"`
	ID    uint32 `json:"id,omitempty"`
}

// Unknown scalars are omitted (equivalently null): a nil pointer means the
// body could not see the value. Zero is always a real observed zero.
type Unit struct {
	Slot        int            `json:"slot"`
	Kind        string         `json:"kind,omitempty"` // party | player | creature
	IsOwner     bool           `json:"is_owner,omitempty"`
	Entry       *uint32        `json:"entry,omitempty"`
	Class       *uint32        `json:"class,omitempty"`
	Race        *uint32        `json:"race,omitempty"`
	Level       *uint32        `json:"level,omitempty"`
	HP          *uint32        `json:"hp,omitempty"`
	HPMax       *uint32        `json:"hp_max,omitempty"`
	PowerType   *uint32        `json:"power_type,omitempty"`
	Power       *uint32        `json:"power,omitempty"`
	PowerMax    *uint32        `json:"power_max,omitempty"`
	Alive       *bool          `json:"alive,omitempty"`
	Pos         *[3]float64    `json:"pos,omitempty"`
	Rel         *[3]float64    `json:"rel,omitempty"`
	Dist        *float64       `json:"dist,omitempty"`
	Facing      *float64       `json:"facing,omitempty"`
	PosAgeMs    *uint64        `json:"pos_age_ms,omitempty"`
	Moving      *bool          `json:"moving,omitempty"`
	Swimming    *bool          `json:"swimming,omitempty"`
	InCombat    *bool          `json:"in_combat,omitempty"`
	Target      *int           `json:"target,omitempty"`
	Attacking   *int           `json:"attacking,omitempty"`
	AttackAgeMs *uint64        `json:"attack_age_ms,omitempty"`
	Casting     *Cast          `json:"casting,omitempty"`
	Auras       *[]Aura        `json:"auras,omitempty"`
	Mark        *uint32        `json:"mark,omitempty"`
	Attackable  *bool          `json:"attackable,omitempty"`
	Hostile     *bool          `json:"hostile,omitempty"`
	Reach       *float64       `json:"reach,omitempty"`
	ComboPoints *uint32        `json:"combo_points,omitempty"`
	RunSpeed    *float64       `json:"run_speed,omitempty"`
	GCDMs       *uint32        `json:"gcd_remaining_ms,omitempty"`
	Fleeing     *bool          `json:"fleeing,omitempty"`
	Keys        *Keys          `json:"keys,omitempty"`
	Ext         map[string]any `json:"ext,omitempty"`
}

type Cast struct {
	Spell       uint32  `json:"spell"`
	RemainingMs *uint32 `json:"remaining_ms,omitempty"`
	Target      *int    `json:"target,omitempty"`
}

type Aura struct {
	Spell       uint32   `json:"spell"`
	Caster      *int     `json:"caster,omitempty"`
	RemainingMs *uint32  `json:"remaining_ms,omitempty"`
	Positive    *bool    `json:"positive,omitempty"`
	Dispel      uint32   `json:"dispel,omitempty"`
	Types       []uint32 `json:"types,omitempty"`
}

type Spell struct {
	Slot        int            `json:"slot"`
	ID          uint32         `json:"id"`
	Ready       *bool          `json:"ready,omitempty"`
	Available   *bool          `json:"available,omitempty"`
	Cost        *uint64        `json:"cost,omitempty"`
	PowerType   *int           `json:"power_type,omitempty"`
	CastMs      *uint32        `json:"cast_ms,omitempty"`
	RangeMin    *float64       `json:"range_min,omitempty"`
	RangeMax    *float64       `json:"range_max,omitempty"`
	CooldownMs  *uint32        `json:"cooldown_ms,omitempty"`
	GCDMs       *uint32        `json:"gcd_ms,omitempty"`
	RemainingMs *uint32        `json:"cooldown_remaining_ms,omitempty"`
	Ext         map[string]any `json:"ext,omitempty"`
}

type Zone struct {
	Spell  uint32      `json:"spell"`
	Caster *int        `json:"caster,omitempty"`
	Rel    *[3]float64 `json:"rel,omitempty"`
	Pos    [3]float64  `json:"pos"`
	Radius float64     `json:"radius"`
	AgeMs  *uint64     `json:"age_ms,omitempty"`
}

type Orders struct {
	Command *Order `json:"command,omitempty"`
	Party   *Order `json:"party,omitempty"`
}

type Order struct {
	Seq   string `json:"seq,omitempty"`
	From  *int   `json:"from,omitempty"`
	Value any    `json:"value,omitempty"`
}

// Last is the most recent own action whose outcome was known when the row
// was built.
type Last struct {
	Tick     uint64 `json:"tick"`
	ActionID string `json:"action_id"`
	Button   string `json:"button"`
	Status   string `json:"status"`
	Reason   any    `json:"reason,omitempty"`
}

type Known struct {
	UnitsComplete *bool `json:"units_complete,omitempty"`
	// UnitsOmitted counts units seen this tick that got no slot (table full).
	UnitsOmitted  int      `json:"units_omitted,omitempty"`
	Spellbook     string   `json:"spellbook"` // full | partial | none
	Zones         *bool    `json:"zones,omitempty"`
	MarksComplete *bool    `json:"marks_complete,omitempty"`
	AurasComplete []int    `json:"auras_complete,omitempty"`
	Estimated     []string `json:"estimated,omitempty"`
	Viewpoint     string   `json:"viewpoint"` // self | observer
	ObserverDist  *float64 `json:"observer_dist,omitempty"`
}

type Observation struct {
	Tick   uint64  `json:"tick"`
	TMs    int64   `json:"t_ms"`
	Map    *uint32 `json:"map,omitempty"`
	Self   Unit    `json:"self"`
	Units  []Unit  `json:"units"`
	Spells []Spell `json:"spells"`
	Zones  []Zone  `json:"zones"`
	Orders *Orders `json:"orders,omitempty"`
	Last   *Last   `json:"last,omitempty"`
	Known  Known   `json:"known"`
}

type Button struct {
	Kind string `json:"kind"` // none | spell | attack | stop_attack | cancel | item | aux
	Slot *int   `json:"slot,omitempty"`
	ID   uint32 `json:"id,omitempty"`
	Aux  string `json:"aux,omitempty"`
}

type Target struct {
	Kind string      `json:"kind"` // keep | unit | self | ground
	Slot *int        `json:"slot,omitempty"`
	Rel  *[3]float64 `json:"rel,omitempty"`
}

// Keys is the level-0 movement label: the movement keys held and the facing
// change during the tick.
type Keys struct {
	Fwd    int     `json:"fwd"`
	Strafe int     `json:"strafe"`
	Turn   float64 `json:"turn"`
	Jump   bool    `json:"jump,omitempty"`
}

type Intent struct {
	Kind     string      `json:"kind"` // keep | hold | to_unit | to_point | follow | step
	Slot     *int        `json:"slot,omitempty"`
	Range    *float64    `json:"range,omitempty"`
	MinRange *float64    `json:"min_range,omitempty"`
	Behind   bool        `json:"behind,omitempty"`
	LOS      bool        `json:"los,omitempty"`
	Rel      *[3]float64 `json:"rel,omitempty"`
	Bearing  *float64    `json:"bearing,omitempty"`
	Ms       *uint32     `json:"ms,omitempty"`
	Jump     bool        `json:"jump,omitempty"`
	Back     bool        `json:"back,omitempty"`
}

type Move struct {
	Intent *Intent `json:"intent,omitempty"`
	Keys   *Keys   `json:"keys,omitempty"`
	// Standing names the movement outputs the decision renewed beside its
	// action (follow_formation, portal_catchup, movement_points), so a row
	// never reads as "no movement" while a policy output moves the body.
	Standing []string `json:"standing,omitempty"`
}

type Action struct {
	Button Button          `json:"button"`
	Target Target          `json:"target"`
	Move   Move            `json:"move"`
	Raw    json.RawMessage `json:"raw,omitempty"`
}

type Row struct {
	T        string         `json:"t"`
	Interval *Interval      `json:"interval,omitempty"`
	Tick     uint64         `json:"tick"`
	TMs      int64          `json:"t_ms"`
	UnixMs   int64          `json:"unix_ms,omitempty"`
	Source   string         `json:"source"`
	Obs      *Observation   `json:"obs"`
	Act      Action         `json:"act"`
	ActionID string         `json:"action_id,omitempty"`
	Seqs     map[string]any `json:"seqs,omitempty"`
	// Carried names context feeds that were not read this tick because the
	// policy asked for them less often. Their entry in Seqs is the sequence
	// of the last delivery, not a new observation. Absent when all were read.
	Carried []string        `json:"carried,omitempty"`
	Clock   any             `json:"clock,omitempty"`
	State   json.RawMessage `json:"state,omitempty"`
	Output  json.RawMessage `json:"output,omitempty"`
	// Estimated names action fields that are inferred, not observed (for a
	// reconstructed row, act.button: "none" means no accepted press).
	Estimated []string `json:"estimated,omitempty"`
	// HostCalls lists action RPCs other callers made on this body since the
	// previous row. Such a row's action is not the whole cause of what the
	// body did next.
	HostCalls []string `json:"host_calls,omitempty"`
	// Dropped names parts of a network's action the harness could not carry
	// out this tick (for example a movement intent beside a button).
	Dropped []string `json:"dropped,omitempty"`
}

// Shadow is the action of the policy that did not act on a tick: a network
// running in shadow beside Lua, or Lua's own decision when a network was in
// control. It joins its row by Tick.
type Shadow struct {
	T      string  `json:"t"`
	Tick   uint64  `json:"tick"`
	Source string  `json:"source"`
	Act    *Action `json:"act,omitempty"`
	// Status: answered | abstained | timeout | late | invalid | unmappable | superseded.
	Status string `json:"status"`
	// ActionID is the ledger ID under which a superseded Lua proposal was
	// closed as not sent; its outcome record joins here, not to a row.
	ActionID string `json:"action_id,omitempty"`
	// Reason is Lua's stated reason for status "held".
	Reason    string          `json:"reason,omitempty"`
	Error     string          `json:"error,omitempty"`
	Dropped   []string        `json:"dropped,omitempty"`
	LatencyMs *int64          `json:"latency_ms,omitempty"`
	State     json.RawMessage `json:"state,omitempty"`
}

// HostCall is one module call made on the body by something other than the
// recorded policy (a Python host, a person's tool, or an out-of-process runner
// on a policy-less body).
type HostCall struct {
	T      string `json:"t"`
	Tick   uint64 `json:"tick"`
	Source string `json:"source"` // host:<caller> | external
	Method string `json:"method"`
	// OperationID is the caller's own operation id, read from Params when the
	// params carry one; it is never generated here. Empty when the params carry
	// none. Only the policy-less external recorder sets it.
	OperationID string          `json:"operation_id,omitempty"`
	Params      json.RawMessage `json:"params,omitempty"`
	// Result is the call's return body, size-capped like Params and absent when
	// the call failed or the body exceeds the cap. Only the policy-less external
	// recorder sets it; the attached-policy recorder keeps Params and Error only.
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
}

// Signal is a result fact for later reward design: a death, a kill, a world
// state (battleground score, flag state). It is never an input to the policy.
type Signal struct {
	T     string `json:"t"`
	Tick  uint64 `json:"tick"`
	Kind  string `json:"kind"` // death | revive | kill | world_state
	Slot  *int   `json:"slot,omitempty"`
	ID    uint32 `json:"id,omitempty"`
	Value int64  `json:"value,omitempty"`
}

// Outcome is one report about an earlier press, joined to its row by ActionID.
type Outcome struct {
	T          string         `json:"t"`
	Tick       uint64         `json:"tick"`
	ActionID   string         `json:"action_id"`
	Status     string         `json:"status"` // sent | accepted | failed | unknown | not_sent
	Reason     map[string]any `json:"reason,omitempty"`
	RawOutcome string         `json:"raw_outcome,omitempty"`
	Seq        string         `json:"seq,omitempty"`
	Payload    any            `json:"payload,omitempty"`
}

type Gap struct {
	T        string `json:"t"`
	FromTick uint64 `json:"from_tick"`
	ToTick   uint64 `json:"to_tick"`
	Reason   string `json:"reason"`
	Dropped  uint64 `json:"dropped,omitempty"`
}

type End struct {
	T        string `json:"t"`
	Reason   string `json:"reason"`
	Rows     uint64 `json:"rows"`
	Complete bool   `json:"complete"`
	// Result summarises the episode's signals by kind.
	Result map[string]uint64 `json:"result,omitempty"`
}

// CanonicalStatus maps a harness action outcome to the row status.
func CanonicalStatus(outcome string) string {
	switch outcome {
	case "transport_accepted", "settled_unverified":
		return "sent"
	case "confirmed":
		return "accepted"
	case "failed":
		return "failed"
	case "not_dispatched":
		return "not_sent"
	case "unknown":
		return "unknown"
	}
	return ""
}

// OutcomeReason keeps the server's own answer where the payload has one.
func OutcomeReason(payload map[string]any) map[string]any {
	reason := map[string]any{}
	if known, _ := payload["server_failure_known"].(bool); known {
		reason["server_failure"] = payload["server_failure"]
	}
	for _, key := range []string{"phase", "grpc_status", "grpc_message", "admissionPhase", "error", "capability"} {
		if value, ok := payload[key]; ok && value != "" && value != nil {
			reason[key] = value
		}
	}
	if len(reason) == 0 {
		return nil
	}
	return reason
}

// Combat is a received server event, independent of the decision cadence.
// Unmapped units stay absent. Never reinterpret a launch as a hit.
type Combat struct {
	T         string  `json:"t"`
	Sequence  uint64  `json:"sequence"`
	UnixMs    int64   `json:"unix_ms"`
	Kind      string  `json:"kind"`
	Source    *int    `json:"source_slot,omitempty"`
	Target    *int    `json:"target_slot,omitempty"`
	Spell     uint32  `json:"spell,omitempty"`
	Count     *uint8  `json:"cast_count,omitempty"`
	Duration  *uint32 `json:"duration_ms,omitempty"`
	Amount    *uint32 `json:"amount,omitempty"`
	Result    *uint32 `json:"result,omitempty"`
	Malformed bool    `json:"malformed,omitempty"`
	Dropped   uint64  `json:"dropped,omitempty"`
}

type Interval struct {
	Previous  uint64 `json:"previous_tick"`
	Elapsed   int64  `json:"elapsed_ms"`
	Missing   uint64 `json:"missing_cycles"`
	Irregular bool   `json:"irregular_time"`
}
