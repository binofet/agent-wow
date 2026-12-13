package policyrecord

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/klauspost/compress/zstd"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Episodes lists episode directories under a recordings root, a body
// directory, or a single episode directory.
func Episodes(root string) ([]string, error) {
	var out []string
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() && (info.Name() == "seg-000000.ndjson.gz" || info.Name() == "seg-000000.ndjson.zst") {
			out = append(out, filepath.Dir(path))
		}
		return nil
	})
	sort.Strings(out)
	return out, err
}

// segmentFiles lists an episode's segments in order. A segment is gzip
// (.ndjson.gz) or zstd (.ndjson.zst); the number in the name orders them
// whichever they are.
func segmentFiles(dir string) ([]string, error) {
	segments, err := filepath.Glob(filepath.Join(dir, "seg-*.ndjson.*"))
	if err != nil {
		return nil, err
	}
	kept := segments[:0]
	for _, name := range segments {
		if strings.HasSuffix(name, ".ndjson.gz") || strings.HasSuffix(name, ".ndjson.zst") {
			kept = append(kept, name)
		}
	}
	sort.Strings(kept)
	return kept, nil
}

// ReadEpisode calls fn for every record of an episode, in file order, with
// observation deltas expanded back to complete values. A truncated final line
// (a recording still being written, or cut short) ends the read cleanly and
// is reported through truncated.
func ReadEpisode(dir string, fn func(segment int, record map[string]any) error) (truncated bool, err error) {
	segments, err := segmentFiles(dir)
	if err != nil {
		return false, err
	}
	if len(segments) == 0 {
		return false, fmt.Errorf("%s holds no segments", dir)
	}
	for index, name := range segments {
		cut, err := readSegment(name, func(record map[string]any) error { return fn(index, record) })
		if err != nil {
			return truncated, fmt.Errorf("%s: %w", filepath.Base(name), err)
		}
		truncated = truncated || cut
	}
	return truncated, nil
}

func readSegment(name string, fn func(map[string]any) error) (bool, error) {
	file, err := os.Open(name)
	if err != nil {
		return false, err
	}
	defer file.Close()
	var stream io.Reader
	if strings.HasSuffix(name, ".zst") {
		decoder, err := zstd.NewReader(file, zstd.WithDecoderConcurrency(1))
		if err != nil {
			return false, err
		}
		defer decoder.Close()
		stream = decoder
	} else if stream, err = gzip.NewReader(file); err != nil {
		return false, err
	}
	reader := bufio.NewReaderSize(stream, 1<<20)
	prev := map[string]map[string]any{}
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) != 0 && line[len(line)-1] == '\n' {
			var record map[string]any
			if json.Unmarshal(line, &record) != nil {
				return true, nil
			}
			expandDelta(record, prev)
			if err := fn(record); err != nil {
				return false, err
			}
		}
		if err != nil {
			// A flushed but unterminated gzip or zstd stream ends with an unexpected
			// EOF; everything before it has been delivered.
			if errors.Is(err, io.EOF) {
				return len(line) != 0, nil
			}
			return true, nil
		}
	}
}

func expandDelta(record map[string]any, prev map[string]map[string]any) {
	kind, _ := record["kind"].(string)
	if record["t"] != "event" || !strings.HasSuffix(kind, "_observation") {
		return
	}
	value, ok := record["value"].(map[string]any)
	if !ok {
		return
	}
	full := map[string]any{}
	for key, v := range value {
		full[key] = v
	}
	for _, key := range list(record["same"]) {
		name, _ := key.(string)
		if old, ok := prev[kind][name]; ok {
			full[name] = old
		} else {
			record["delta_unresolved"] = true
		}
	}
	prev[kind] = full
	record["value"] = full
	delete(record, "same")
}

// Report is the validator's summary of one or more episodes.
type Report struct {
	Episodes    int
	Segments    int
	Bytes       int64
	Rows        uint64
	BySource    map[string]uint64
	Buttons     map[string]uint64
	Targets     map[string]uint64
	Intents     map[string]uint64
	KeysKnown   uint64
	Outcomes    map[string]uint64 // final status per press
	NotSent     map[string]uint64 // capability of presses never written
	Failures    map[string]uint64 // server failure code or phase
	Presses     uint64            // rows with an action id
	Unsettled   uint64            // presses with no outcome record
	Coverage    map[string]uint64 // field -> rows (or unit entries) where known
	UnitEntries uint64
	Events      map[string]uint64
	Signals     map[string]uint64
	HostCalls   map[string]uint64
	HostRows    uint64 // rows with a host call since the previous row
	// Shadow counts the records of the policy that did not act, by source and
	// status. Compared is how many carried an action and joined a row;
	// AgreeButton and AgreeAction count those equal to the row's action.
	Shadow            map[string]uint64
	ShadowCompared    uint64
	ShadowAgreeButton uint64
	ShadowAgreeAction uint64
	ShadowMsMedian    int64
	ShadowMsMax       int64
	Gaps              uint64
	Dropped           uint64
	Truncated         int
	Ends              map[string]uint64
	TickMsMedian      int64
	TickMsMax         int64
	Problems          []string
}

var selfFields = []string{"hp", "power", "pos", "facing", "moving", "in_combat", "alive", "class", "level", "target", "auras", "casting", "gcd_remaining_ms", "keys"}
var unitFields = []string{"hp", "pos", "rel", "moving", "target", "attacking", "casting", "auras", "alive", "level", "hostile"}

func (r *Report) problem(format string, args ...any) {
	if len(r.Problems) < 50 {
		r.Problems = append(r.Problems, fmt.Sprintf(format, args...))
	}
}

// Validate reads every episode under root, checks the alignment invariants
// (known format, rows after their slot assignments, outcomes that join to a
// row, resolvable deltas, increasing ticks) and gathers the summary.
func Validate(root string) (*Report, error) {
	episodes, err := Episodes(root)
	if err != nil {
		return nil, err
	}
	if len(episodes) == 0 {
		return nil, fmt.Errorf("no episodes under %s", root)
	}
	r := &Report{BySource: map[string]uint64{}, Buttons: map[string]uint64{}, Targets: map[string]uint64{}, Intents: map[string]uint64{},
		Outcomes: map[string]uint64{}, NotSent: map[string]uint64{}, Failures: map[string]uint64{}, Coverage: map[string]uint64{},
		Events: map[string]uint64{}, Ends: map[string]uint64{}, Signals: map[string]uint64{}, HostCalls: map[string]uint64{}, Shadow: map[string]uint64{}}
	var deltas, latencies []int64
	for _, dir := range episodes {
		r.Episodes++
		name := filepath.Base(dir)
		segments, _ := segmentFiles(dir)
		r.Segments += len(segments)
		for _, segment := range segments {
			if info, err := os.Stat(segment); err == nil {
				r.Bytes += info.Size()
			}
		}
		units, spells := map[int]bool{}, map[int]bool{}
		pressed := map[string]string{} // action id -> button label
		final := map[string]map[string]any{}
		acted, shadows := map[uint64][2]string{}, map[uint64][2]string{}
		superseded := map[string]bool{}
		var lastTick uint64
		var lastMs int64
		first, ended, seenSegment := true, false, -1
		truncated, err := ReadEpisode(dir, func(segment int, record map[string]any) error {
			kind, _ := record["t"].(string)
			if segment != seenSegment {
				seenSegment = segment
				if kind != "header" {
					r.problem("%s segment %d does not start with a header", name, segment)
				}
				units, spells = map[int]bool{}, map[int]bool{}
			}
			switch kind {
			case "header":
				if record["format"] != Format {
					return fmt.Errorf("unknown format %v", record["format"])
				}
				if version, _ := num(record["schema_version"]); int(version) != SchemaVersion {
					return fmt.Errorf("unknown schema_version %v", record["schema_version"])
				}
			case "slot":
				slot, _ := num(record["slot"])
				table := units
				if record["table"] == "spell" {
					table = spells
				}
				if record["op"] == "release" {
					delete(table, int(slot))
				} else {
					table[int(slot)] = true
				}
			case "event":
				name, _ := record["kind"].(string)
				r.Events[name]++
				if record["delta_unresolved"] == true {
					r.problem("%s event %v has an unresolvable delta", filepath.Base(dir), record["seq"])
				}
			case "signal":
				kind, _ := record["kind"].(string)
				r.Signals[kind]++
			case "host":
				method, _ := record["method"].(string)
				r.HostCalls[method]++
			case "shadow":
				source, _ := record["source"].(string)
				status, _ := record["status"].(string)
				r.Shadow[source+" "+status]++
				if ms, ok := num(record["latency_ms"]); ok {
					latencies = append(latencies, int64(ms))
				}
				if id, _ := record["action_id"].(string); id != "" {
					superseded[id] = true
				}
				if act := obj(record["act"]); act != nil {
					tick, _ := num(record["tick"])
					shadows[uint64(tick)] = ActionKey(act)
				}
			case "gap":
				r.Gaps++
				dropped, _ := num(record["dropped"])
				r.Dropped += uint64(dropped)
			case "end":
				ended = true
				reason, _ := record["reason"].(string)
				r.Ends[reason]++
			case "outcome":
				id, _ := record["action_id"].(string)
				final[id] = record
			case "row":
				r.Rows++
				source, _ := record["source"].(string)
				if i := strings.IndexByte(source, ':'); i > 0 {
					source = source[:i]
				}
				r.BySource[source]++
				tick, _ := num(record["tick"])
				ms, _ := num(record["t_ms"])
				if !first && uint64(tick) <= lastTick {
					r.problem("%s tick %d does not follow %d", name, uint64(tick), lastTick)
				}
				if !first {
					deltas = append(deltas, int64(ms)-lastMs)
				}
				first, lastTick, lastMs = false, uint64(tick), int64(ms)
				r.row(name, record, units, spells, pressed)
				acted[uint64(tick)] = ActionKey(obj(record["act"]))
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("%s: %w", dir, err)
		}
		if truncated || !ended {
			r.Truncated++
		}
		for id, label := range pressed {
			outcome := final[id]
			if outcome == nil {
				r.Unsettled++
				continue
			}
			status, _ := outcome["status"].(string)
			r.Outcomes[status]++
			reason := obj(outcome["reason"])
			switch status {
			case "not_sent":
				r.NotSent[label]++
			case "failed":
				switch {
				case reason["server_failure"] != nil:
					r.Failures[fmt.Sprintf("server_failure=%v", reason["server_failure"])]++
				case reason["phase"] != nil:
					r.Failures[fmt.Sprint(reason["phase"])]++
				default:
					r.Failures["other"]++
				}
			}
		}
		for tick, shadow := range shadows {
			row, ok := acted[tick]
			if !ok {
				continue
			}
			r.ShadowCompared++
			if row[0] == shadow[0] {
				r.ShadowAgreeButton++
			}
			if row == shadow {
				r.ShadowAgreeAction++
			}
		}
		for id := range final {
			if _, ok := pressed[id]; !ok && !superseded[id] {
				r.problem("%s outcome for action %s has no row", name, id)
			}
		}
	}
	sort.Slice(deltas, func(i, j int) bool { return deltas[i] < deltas[j] })
	if len(deltas) != 0 {
		r.TickMsMedian, r.TickMsMax = deltas[len(deltas)/2], deltas[len(deltas)-1]
	}
	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	if len(latencies) != 0 {
		r.ShadowMsMedian, r.ShadowMsMax = latencies[len(latencies)/2], latencies[len(latencies)-1]
	}
	return r, nil
}

// ActionKey reduces an action to what two policies are compared on: the
// button (with its spell) and the button together with its target.
func ActionKey(action map[string]any) [2]string {
	button, target := obj(action["button"]), obj(action["target"])
	kind, _ := button["kind"].(string)
	if kind == "" {
		kind = "none"
	}
	key := kind
	if kind == "spell" {
		key += fmt.Sprint(":", button["id"])
	}
	targetKind, _ := target["kind"].(string)
	if targetKind == "" {
		targetKind = "keep"
	}
	return [2]string{key, key + " " + targetKind + fmt.Sprint(":", target["slot"])}
}

func (r *Report) row(episode string, record map[string]any, units, spells map[int]bool, pressed map[string]string) {
	observation, action := obj(record["obs"]), obj(record["act"])
	if observation == nil || action == nil {
		r.problem("%s row %v lacks obs or act", episode, record["tick"])
		return
	}
	self := obj(observation["self"])
	for _, field := range selfFields {
		if self[field] != nil {
			r.Coverage["self."+field]++
		}
	}
	checkUnit := func(where string, v any) {
		if n, ok := num(v); ok && v != nil && !units[int(n)] {
			r.problem("%s row %v %s uses unassigned unit slot %d", episode, record["tick"], where, int(n))
		}
	}
	checkUnit("self.target", self["target"])
	for _, entry := range list(observation["units"]) {
		unit := obj(entry)
		r.UnitEntries++
		checkUnit("units.slot", unit["slot"])
		checkUnit("units.target", unit["target"])
		checkUnit("units.attacking", unit["attacking"])
		for _, field := range unitFields {
			if unit[field] != nil {
				r.Coverage["units."+field]++
			}
		}
	}
	for _, entry := range list(observation["spells"]) {
		if n, ok := num(obj(entry)["slot"]); ok && !spells[int(n)] {
			r.problem("%s row %v lists unassigned spell slot %d", episode, record["tick"], int(n))
		}
	}
	known := obj(observation["known"])
	if known["units_complete"] == true {
		r.Coverage["known.units_complete"]++
	}
	if omitted, _ := num(known["units_omitted"]); omitted > 0 {
		r.Coverage["known.units_omitted (rows)"]++
	}
	if known["spellbook"] == "full" {
		r.Coverage["known.spellbook_full"]++
	}
	if observation["last"] != nil {
		r.Coverage["last"]++
	}
	if observation["orders"] != nil {
		r.Coverage["orders"]++
	}
	button := obj(action["button"])
	label, _ := button["kind"].(string)
	if aux, _ := button["aux"].(string); label == "aux" {
		label = "aux:" + aux
	}
	r.Buttons[label]++
	if n, ok := num(button["slot"]); ok && button["slot"] != nil && label == "spell" && !spells[int(n)] {
		r.problem("%s row %v presses unassigned spell slot %d", episode, record["tick"], int(n))
	}
	target := obj(action["target"])
	kind, _ := target["kind"].(string)
	r.Targets[kind]++
	checkUnit("act.target", target["slot"])
	move := obj(action["move"])
	if intent := obj(move["intent"]); intent != nil {
		kind, _ := intent["kind"].(string)
		r.Intents[kind]++
	} else {
		r.Intents["(none)"]++
	}
	if move["keys"] != nil {
		r.KeysKnown++
	}
	for _, standing := range list(move["standing"]) {
		r.Intents["standing:"+fmt.Sprint(standing)]++
	}
	if len(list(record["host_calls"])) != 0 {
		r.HostRows++
	}
	if id, _ := record["action_id"].(string); id != "" {
		r.Presses++
		if capability, _ := obj(action["raw"])["capability"].(string); capability != "" {
			label = capability
		}
		pressed[id] = strings.TrimPrefix(label, "aux:")
	}
}

func sortedCounts(m map[string]uint64) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if m[keys[i]] != m[keys[j]] {
			return m[keys[i]] > m[keys[j]]
		}
		return keys[i] < keys[j]
	})
	return keys
}

// Print writes the report as plain text.
func (r *Report) Print(w io.Writer) {
	fmt.Fprintf(w, "episodes %d  segments %d  compressed bytes %d  rows %d\n", r.Episodes, r.Segments, r.Bytes, r.Rows)
	if r.Rows != 0 {
		fmt.Fprintf(w, "bytes per row %d  unit entries per row %.1f  row interval ms: median %d, max %d\n",
			r.Bytes/int64(r.Rows), float64(r.UnitEntries)/float64(r.Rows), r.TickMsMedian, r.TickMsMax)
	}
	section := func(title string, m map[string]uint64, total uint64) {
		if len(m) == 0 {
			return
		}
		fmt.Fprintf(w, "\n%s\n", title)
		for _, key := range sortedCounts(m) {
			if total != 0 {
				fmt.Fprintf(w, "  %-34s %8d  %5.1f%%\n", key, m[key], 100*float64(m[key])/float64(total))
			} else {
				fmt.Fprintf(w, "  %-34s %8d\n", key, m[key])
			}
		}
	}
	section("rows by source", r.BySource, r.Rows)
	section("action: button", r.Buttons, r.Rows)
	section("action: target", r.Targets, r.Rows)
	section("action: move intent", r.Intents, r.Rows)
	fmt.Fprintf(w, "\naction: move keys known %d  %.1f%%\n", r.KeysKnown, pct(r.KeysKnown, r.Rows))
	fmt.Fprintf(w, "\npresses with an action id %d, without any outcome record %d\n", r.Presses, r.Unsettled)
	section("final outcome per press", r.Outcomes, r.Presses)
	section("not_sent by capability", r.NotSent, 0)
	section("failed by reason", r.Failures, 0)
	fmt.Fprintf(w, "\nmask coverage (share of rows, or of %d unit entries, where the field is known)\n", r.UnitEntries)
	keys := make([]string, 0, len(r.Coverage))
	for key := range r.Coverage {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		total := r.Rows
		if strings.HasPrefix(key, "units.") {
			total = r.UnitEntries
		}
		fmt.Fprintf(w, "  %-34s %8d  %5.1f%%\n", key, r.Coverage[key], pct(r.Coverage[key], total))
	}
	for _, field := range selfFields {
		if r.Coverage["self."+field] == 0 {
			fmt.Fprintf(w, "  %-34s %8d  %5.1f%%\n", "self."+field, 0, 0.0)
		}
	}
	section("result signals", r.Signals, 0)
	if len(r.HostCalls) != 0 {
		fmt.Fprintf(w, "\nrows preceded by a call from another actor %d  %.1f%%\n", r.HostRows, pct(r.HostRows, r.Rows))
	}
	section("calls from other actors, by method", r.HostCalls, 0)
	section("shadow records, by source and status", r.Shadow, 0)
	if r.ShadowCompared != 0 {
		fmt.Fprintf(w, "\nshadow actions joined to a row %d: same button %.1f%%, same button and target %.1f%%; latency ms median %d, max %d\n",
			r.ShadowCompared, pct(r.ShadowAgreeButton, r.ShadowCompared), pct(r.ShadowAgreeAction, r.ShadowCompared), r.ShadowMsMedian, r.ShadowMsMax)
	}
	section("raw events", r.Events, 0)
	section("episode ends", r.Ends, 0)
	fmt.Fprintf(w, "\ngaps %d (ticks or records lost %d)  episodes without a clean end %d\n", r.Gaps, r.Dropped, r.Truncated)
	if len(r.Problems) == 0 {
		fmt.Fprintln(w, "alignment checks: ok")
		return
	}
	fmt.Fprintf(w, "alignment checks: %d problem(s)\n", len(r.Problems))
	for _, problem := range r.Problems {
		fmt.Fprintln(w, "  "+problem)
	}
}

func pct(n, total uint64) float64 {
	if total == 0 {
		return 0
	}
	return 100 * float64(n) / float64(total)
}
