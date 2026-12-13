package modrt

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"
)

type recordedLogs struct {
	mu      sync.Mutex
	level   slog.Level
	records []slog.Record
}

func (h *recordedLogs) Enabled(_ context.Context, l slog.Level) bool { return l >= h.level }
func (h *recordedLogs) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.records = append(h.records, r)
	return nil
}
func (h *recordedLogs) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *recordedLogs) WithGroup(string) slog.Handler      { return h }

func (h *recordedLogs) attrs(i int) map[string]slog.Value {
	out := map[string]slog.Value{}
	h.records[i].Attrs(func(a slog.Attr) bool { out[a.Key] = a.Value; return true })
	return out
}

func TestModuleCallLogSummarisesOrdinaryCallsAndKeepsFailuresAndSlowOnes(t *testing.T) {
	interval := callLogInterval
	callLogInterval = time.Hour
	t.Cleanup(func() { callLogInterval = interval })
	logs := &recordedLogs{level: slog.LevelDebug}
	m := &Manager{logger: slog.New(logs)}
	for i := 0; i < 500; i++ {
		m.logCall("buddy-actions", "buddy-world", "/w/Snapshot", time.Duration(i%4+1)*time.Millisecond, nil)
		m.logCall("jsonrpc", "buddy-actions", "/a/Status", time.Millisecond, nil)
	}
	if len(logs.records) != 0 {
		t.Fatal("ordinary calls were logged one by one", len(logs.records))
	}
	m.logCall("lua", "buddy-actions", "/a/CastHeal", time.Millisecond, errors.New("refused"))
	m.logCall("jsonrpc", "buddy-inventory", "/i/GetState", callLogSlow, nil)
	if len(logs.records) != 2 || logs.records[0].Message != "module call" || logs.attrs(0)["status"].String() != "Unknown" ||
		logs.attrs(1)["method"].String() != "/i/GetState" || logs.attrs(1)["duration"].Duration() != callLogSlow {
		t.Fatal("a failed or slow call was not logged at once", logs.records)
	}
	callLogInterval = 0 // the next ordinary call closes the window
	m.logCall("jsonrpc", "buddy-actions", "/a/Status", time.Millisecond, nil)
	if len(logs.records) != 4 {
		t.Fatal("window did not produce one line per caller, module and method", len(logs.records))
	}
	first, second := logs.attrs(2), logs.attrs(3)
	if logs.records[2].Message != "module calls" || first["method"].String() != "/w/Snapshot" || first["count"].Uint64() != 500 ||
		first["total"].Duration() != 1250*time.Millisecond || first["max"].Duration() != 4*time.Millisecond ||
		second["method"].String() != "/a/Status" || second["count"].Uint64() != 501 {
		t.Fatal("summary is wrong", first, second)
	}
	m.logCall("jsonrpc", "buddy-actions", "/a/Status", time.Millisecond, nil)
	if got := logs.attrs(len(logs.records) - 1)["count"].Uint64(); got != 1 {
		t.Fatal("a new window carried old counts", got)
	}

	quiet := &recordedLogs{level: slog.LevelInfo}
	off := &Manager{logger: slog.New(quiet)}
	off.logCall("lua", "buddy-actions", "/a/CastHeal", time.Second, errors.New("refused"))
	if len(quiet.records) != 0 || off.calls.rows != nil {
		t.Fatal("call log did work with DEBUG disabled")
	}
}
