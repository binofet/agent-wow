package behavior

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// roundTripPrepare is how prepareTimedEvent detached an event before the
// direct copy: encode once for the byte bound, then decode with UseNumber.
// It is the reference the direct copy must equal.
func roundTripPrepare(event Event, valueBytes int, clock *ClockReading) (queuedEvent, error) {
	body := map[string]any{"kind": event.Kind, "value": objectOrEmpty(event.Value)}
	if clock != nil {
		body["clock"] = clock.frame()
	}
	out := queuedEvent{}
	if r := event.Receipt; r != nil {
		out.actionID, out.outcome = r.ActionID, r.Outcome
		body["receipt"] = map[string]any{"action_id": fmt.Sprint(r.ActionID), "outcome": string(r.Outcome), "payload": objectOrEmpty(r.Payload)}
	}
	body["sequence"] = "18446744073709551615"
	raw, err := encodeSessionInput(body, valueBytes)
	if err != nil {
		return queuedEvent{}, fmt.Errorf("invalid behavior event: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&out.body); err != nil {
		return queuedEvent{}, err
	}
	out.bytes = len(raw)
	return out, nil
}

func samePrepared(t *testing.T, name string, event Event, valueBytes int) {
	t.Helper()
	clock := &ClockReading{MonotonicMs: 7, UnixMs: 1797305122081}
	want, wantErr := roundTripPrepare(event, valueBytes, clock)
	got, gotErr := prepareTimedEvent(event, valueBytes, clock)
	if (wantErr == nil) != (gotErr == nil) {
		t.Fatalf("%s: round trip error %v, direct error %v", name, wantErr, gotErr)
	}
	if wantErr != nil {
		return
	}
	if got.bytes != want.bytes || got.actionID != want.actionID || got.outcome != want.outcome {
		t.Fatalf("%s: bytes %d/%d action %d/%d outcome %q/%q", name, got.bytes, want.bytes, got.actionID, want.actionID, got.outcome, want.outcome)
	}
	// The values are identical, Go types included; so are the JSON the
	// recorder writes and every value Lua receives.
	gotJSON, _ := json.Marshal(got.body)
	wantJSON, _ := json.Marshal(want.body)
	if !bytes.Equal(gotJSON, wantJSON) {
		t.Fatalf("%s: encodings differ\n got %.400s\nwant %.400s", name, gotJSON, wantJSON)
	}
	if !reflect.DeepEqual(got.body, want.body) || !reflect.DeepEqual(luaVisible(got.body), luaVisible(want.body)) {
		g, _ := json.Marshal(got.body)
		w, _ := json.Marshal(want.body)
		t.Fatalf("%s: bodies differ\n got %.400s\nwant %.400s", name, g, w)
	}
	// Equal values are not enough: the copy must share nothing with the input.
	if event.Value != nil {
		assertDetached(t, name, event.Value, got.body["value"])
	}
}

// luaVisible is a value as toLua hands it to Lua: every number a float64.
func luaVisible(value any) any {
	switch v := value.(type) {
	case json.Number:
		f, err := v.Float64()
		if err != nil {
			return "bad number " + string(v)
		}
		return f
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, child := range v {
			out[k] = luaVisible(child)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, child := range v {
			out[i] = luaVisible(child)
		}
		return out
	}
	return value
}

// assertDetached fails if any map or slice of out is one of in's.
func assertDetached(t *testing.T, name string, in, out any) {
	t.Helper()
	switch v := in.(type) {
	case map[string]any:
		o, _ := out.(map[string]any)
		if v != nil && o != nil && reflect.ValueOf(v).UnsafePointer() == reflect.ValueOf(o).UnsafePointer() {
			t.Fatalf("%s: a map is shared with the input", name)
		}
		for k, child := range v {
			assertDetached(t, name, child, o[k])
		}
	case []any:
		o, _ := out.([]any)
		if len(v) != 0 && len(o) != 0 && &v[0] == &o[0] {
			t.Fatalf("%s: a slice is shared with the input", name)
		}
		for i := range min(len(v), len(o)) {
			assertDetached(t, name, v[i], o[i])
		}
	}
}

// Live observations of each policy feed from three bodies (a Dire Maul mage,
// a Warsong player and a questing companion), read from their clients'
// public RPC on 14 December 2026, as the host hands them over: decoded JSON.
func liveObservations(t testing.TB) map[string]map[string]any {
	paths, err := filepath.Glob(filepath.Join("testdata", "observations", "*.json.gz"))
	if err != nil || len(paths) == 0 {
		t.Fatal("no recorded observations", err)
	}
	out := map[string]map[string]any{}
	for _, path := range paths {
		file, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		reader, err := gzip.NewReader(file)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(reader)
		file.Close()
		if err != nil {
			t.Fatal(err)
		}
		var value map[string]any
		if err := json.Unmarshal(raw, &value); err != nil {
			t.Fatal(path, err)
		}
		out[strings.TrimSuffix(filepath.Base(path), ".json.gz")] = value
	}
	return out
}

func TestDirectDetachEqualsTheJSONRoundTripOnLiveObservations(t *testing.T) {
	observations := liveObservations(t)
	if len(observations) < 12 {
		t.Fatalf("only %d recorded observations", len(observations))
	}
	for name, value := range observations {
		samePrepared(t, name, Event{Kind: "encounter_observation", Value: value}, DefaultSessionValueBytes)
		samePrepared(t, name+"/receipt", Event{Kind: "action_result", Value: value,
			Receipt: &ActionReceipt{ActionID: 12, Outcome: ActionTransportAccepted, Payload: map[string]any{"spellId": 10.0}}}, DefaultSessionValueBytes)
		// At the byte bound both refuse alike.
		want, _ := roundTripPrepare(Event{Kind: "x", Value: value}, DefaultSessionValueBytes, nil)
		samePrepared(t, name+"/at-bound", Event{Kind: "x", Value: value}, want.bytes+40)
		samePrepared(t, name+"/over-bound", Event{Kind: "x", Value: value}, want.bytes/2)
	}
}

func TestDirectDetachEqualsTheJSONRoundTripOnEdgeValues(t *testing.T) {
	cases := map[string]any{
		"floats":      []any{0.0, math.Copysign(0, -1), 0.1, 1.0 / 3, 1e-6, 9.99e-7, 1e-7, 123456789.125, -2.5e-9, 9007199254740991.0, -9007199254740991.0},
		"too large":   9007199254740993.0,
		"nan":         math.NaN(),
		"ints":        []any{int(-3), int64(1) << 52, int32(-7), uint(9), uint64(1) << 53, uint32(4294967295)},
		"too large u": uint64(1) << 60,
		"float32":     []any{float32(0.1), float32(1e-7), float32(3.4e20), float32(-1.5)},
		"numbers":     []any{json.Number("12"), json.Number("-0.5e-3"), json.Number("1E2")},
		"bad number":  json.Number("1x"),
		"empty num":   json.Number(""),
		"strings":     []any{"", "a<b>&c", "line sep ", "quote\"back\\slash", "tab\tnl\n", "\x00ctl", "émoji 🙂"},
		"bad utf8":    "a\xffb",
		"bad key":     map[string]any{"a\xff": 1.0},
		"nested":      map[string]any{"a": map[string]any{"b": []any{map[string]any{}, []any{}, true, false, "x"}}, "empty": map[string]any{}},
		"nil map":     map[string]any(nil),
		"nil slice":   []any(nil),
		"null value":  nil,
		"null in arr": []any{1.0, nil},
	}
	for name, value := range cases {
		samePrepared(t, name, Event{Kind: "edge", Value: map[string]any{"v": value, "keep": "x"}}, DefaultSessionValueBytes)
	}
	samePrepared(t, "nil value", Event{Kind: "edge"}, DefaultSessionValueBytes)
}

// Random nested values of the shapes the host hands over.
func TestDirectDetachEqualsTheJSONRoundTripOnRandomValues(t *testing.T) {
	random := rand.New(rand.NewPCG(14, 12))
	var value func(depth int) any
	value = func(depth int) any {
		switch n := random.IntN(10); {
		case n < 2 && depth < 5:
			object := map[string]any{}
			for i := range random.IntN(6) {
				object[fmt.Sprintf("k%d%s", i, string(rune('a'+random.IntN(26))))] = value(depth + 1)
			}
			return object
		case n < 4 && depth < 5:
			list := make([]any, random.IntN(5))
			for i := range list {
				list[i] = value(depth + 1)
			}
			return list
		case n == 4:
			return random.Float64() * math.Pow(10, float64(random.IntN(30)-15))
		case n == 5:
			return float64(random.Int64N(1<<53)) - float64(1<<52)
		case n == 6:
			return random.IntN(2) == 0
		case n == 7:
			return fmt.Sprintf("s<%d>&%c", random.IntN(1000), rune(0x20+random.IntN(0x2100)))
		case n == 8:
			return uint64(random.Int64N(1 << 53))
		default:
			return json.Number(fmt.Sprint(random.Int64N(1 << 40)))
		}
	}
	for i := range 2000 {
		root := map[string]any{"root": value(0)}
		samePrepared(t, fmt.Sprintf("random %d", i), Event{Kind: "random", Value: root}, DefaultSessionValueBytes)
	}
}

// BenchmarkPrepareLiveEncounter compares the round trip with the direct copy
// on the Dire Maul mage's encounter observation (86 KB).
//
//	nice -n 19 go test -run '^$' -bench BenchmarkPrepareLiveEncounter -benchmem ./pkg/behavior/
func BenchmarkPrepareLiveEncounter(b *testing.B) {
	value := liveObservations(b)["8612-buddy-actions.encounter_observation"]
	event := Event{Kind: "encounter_observation", Value: value}
	b.Run("json_round_trip", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			if _, err := roundTripPrepare(event, DefaultSessionValueBytes, nil); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("direct", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			if _, err := prepareTimedEvent(event, DefaultSessionValueBytes, nil); err != nil {
				b.Fatal(err)
			}
		}
	})
}
