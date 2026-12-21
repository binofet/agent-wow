package observercapture

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func checkpointFixture(t *testing.T) (*checkpointCursor, header) {
	t.Helper()
	now := time.Unix(100, 0)
	h := header{Format: LiveFormat, Source: LiveSource, StartedAt: &now, SessionID: "fixture", Character: character{GUID: 7, Name: "Watcher"}, Selection: &SyntheticSelection{Race: 1, Class: 1}}
	c, err := startCheckpoint(h)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []packet{worldRow(1, opcode.SMSGLoginVerifyWorld, make([]byte, 20)), worldRow(2, opcode.SMSGInitWorldStates, make([]byte, 14)), worldRow(3, opcode.SMSGUpdateObject, syntheticTestSelfCreate(7))} {
		us := int64(p.Sequence-1) * 100
		p.AtUS = &us
		if err := c.commit(t.Context(), p, int64(p.Sequence)*300); err != nil {
			t.Fatal(err)
		}
	}
	next := now.Add(600 * time.Microsecond)
	h.Segment, h.StartedAt = 1, &next
	return c, h
}

func TestCheckpointCursorRotation(t *testing.T) {
	c, h := checkpointFixture(t)
	cut, err := c.snapshot(t.Context())
	if err != nil || cut.sequence != 3 || cut.atUS != 200 || cut.segment != 0 || cut.end != 900 {
		t.Fatal("wrong boundary", err)
	}
	if err := c.rotate(liveContinuation{Continuation: 1}, h); err != nil {
		t.Fatal(err)
	}
	if _, err := c.snapshot(t.Context()); err == nil {
		t.Fatal("cut between files")
	}
	p := worldRow(4, opcode.SMSGUpdateWorldState, []byte{1, 0, 0, 0, 42, 0, 0, 0})
	us := int64(50)
	p.AtUS = &us
	if err := c.commit(t.Context(), p, 400); err != nil {
		t.Fatal(err)
	}
	next, err := c.snapshot(t.Context())
	if err != nil || next.segment != 1 || next.end != 400 || next.offsetUS != 600 || next.atUS != 650 || next.sequence != 4 || next.states[18] != 42 || len(cut.states) != 14 {
		t.Fatal("wrong successor", err)
	}
	if c.commit(t.Context(), p, 500) == nil {
		t.Fatal("duplicate")
	}
	if _, err := c.snapshot(t.Context()); err == nil {
		t.Fatal("cut after duplicate")
	}
}

func TestCheckpointCursorLossAndStop(t *testing.T) {
	for name, change := range map[string]func(*header){
		"selection": func(h *header) { h.Selection.Level++ },
		"session":   func(h *header) { h.SessionID = "other" },
		"actor":     func(h *header) { h.Character.GUID++ },
		"gap":       func(h *header) { h.Segment++ },
		"clock":     func(h *header) { *h.StartedAt = h.StartedAt.Add(-time.Second) },
	} {
		t.Run(name, func(t *testing.T) {
			c, h := checkpointFixture(t)
			change(&h)
			if c.rotate(liveContinuation{Continuation: h.Segment}, h) == nil {
				t.Fatal("bad continuation")
			}
			if _, err := c.snapshot(t.Context()); err == nil {
				t.Fatal("stale state")
			}
		})
	}
	c, _ := checkpointFixture(t)
	ctx, cancel := context.WithCancelCause(t.Context())
	cause := errors.New("withdrawn")
	cancel(cause)
	if _, err := c.snapshot(ctx); !errors.Is(err, cause) {
		t.Fatal(err)
	}
	if _, err := c.snapshot(t.Context()); err == nil {
		t.Fatal("revived withdrawn cut")
	}
}
