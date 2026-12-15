package behavior

import (
	"context"
	"testing"
)

// Exporting the whole Lua state after every queued event was a large share of
// an idle companion's CPU (Tobin, 15 Dec: about 0.06 of 0.89 cores). A drain
// now exports once for the prefix it applied, and the committed checkpoint
// still matches the committed cursor.
func TestDrainExportsTheCheckpointOncePerPrefix(t *testing.T) {
	const source = `
local applied, exports = 0, 0
return {
    decide = function(frame) return {applied=applied, exports=exports} end,
    on_event = function(event) applied = applied + 1; return true end,
    export_state = function()
        exports = exports + 1
        return {version=1, data={applied=applied, exports=exports}}
    end,
    import_state = function(s) applied, exports = s.data.applied, s.data.exports; return true end,
}`
	s := newTestSessionWithPolicy(t, source)
	for i := 0; i < 4; i++ {
		if _, err := s.Enqueue(Event{Kind: "observation", Value: map[string]any{"label": "x"}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	state, err := s.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	data, _ := state.Checkpoint["data"].(map[string]any)
	// One export when the session started, one for the drained prefix (it
	// was five: one per event).
	if data["applied"] != 4.0 || data["exports"] != 2.0 {
		t.Fatalf("checkpoint %v: want 4 events applied with a single drain export", data)
	}
	if state.Status.Cursor != 4 {
		t.Fatalf("cursor %d, want 4 committed with the checkpoint", state.Status.Cursor)
	}
}
