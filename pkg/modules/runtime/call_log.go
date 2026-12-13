package modrt

import (
	"context"
	"log/slog"
	"sort"
	"sync"
	"time"

	"google.golang.org/grpc/status"
)

// One DEBUG line per relayed call was about 140 lines a second for each body,
// identical in everything but its duration. Ordinary calls are now counted
// and reported as one line per caller, module and method each interval. A
// call that failed or was slow is still logged on its own, at once.
var callLogInterval, callLogSlow = 10 * time.Second, 250 * time.Millisecond

type callLogKey struct{ caller, module, method string }

type callLogRow struct {
	count      uint64
	total, max time.Duration
}

type callLog struct {
	mu      sync.Mutex
	started time.Time
	rows    map[callLogKey]*callLogRow
}

func (m *Manager) logCall(caller, module, method string, took time.Duration, err error) {
	if !m.logger.Enabled(context.Background(), slog.LevelDebug) {
		return
	}
	if err != nil || took >= callLogSlow {
		m.logger.Debug("module call", "caller", caller, "module", module, "method", method, "duration", took, "status", status.Code(err).String())
		return
	}
	now := time.Now()
	c := &m.calls
	c.mu.Lock()
	if c.rows == nil {
		c.rows, c.started = map[callLogKey]*callLogRow{}, now
	}
	key := callLogKey{caller, module, method}
	row := c.rows[key]
	if row == nil {
		row = &callLogRow{}
		c.rows[key] = row
	}
	row.count++
	row.total += took
	row.max = max(row.max, took)
	var due map[callLogKey]*callLogRow
	window := now.Sub(c.started)
	if window >= callLogInterval {
		due, c.rows = c.rows, nil
	}
	c.mu.Unlock()
	if due == nil {
		return
	}
	keys := make([]callLogKey, 0, len(due))
	for key := range due {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool { return due[keys[i]].total > due[keys[j]].total })
	for _, key := range keys {
		row := due[key]
		m.logger.Debug("module calls", "caller", key.caller, "module", key.module, "method", key.method, "status", "OK",
			"count", row.count, "total", row.total, "max", row.max, "window", window)
	}
}
