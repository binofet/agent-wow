package behavior

import (
	"encoding/json"
	"math"
	"math/rand/v2"
	"testing"
)

// encodedJSONSize must equal len(json.Marshal) for every value, and fail
// exactly when json.Marshal fails, because it decides the policy byte bounds.
func TestEncodedJSONSizeMatchesJSONMarshal(t *testing.T) {
	strings := []string{"", "a", "Tahoka", `q"uote`, `back\slash`, "<b>&amp;</b>", "line\nbreak", "tab\t", "\x00\x1f", "\b\f",
		"é€😀", "  ", "bad\xffutf8", "\xe2\x80", "\x7f", "ゴブリン", "100%", "/path/to"}
	floats := []float64{0, math.Copysign(0, -1), 1, -1, 0.5, 1e-6, 9.99e-7, 1e-7, 1.5e-300, 5e-324, 1e20, 1e21, 123456789012345678901234.0,
		-1e21, 9007199254740993, 3.141592653589793, 1.0 / 3, math.MaxFloat64, -math.SmallestNonzeroFloat64, 1e100, 2.5e-10, 1e-10}
	numbers := []string{"", "0", "-0", "7", "-12", "012", "1.", ".5", "1.25", "1e5", "1E+5", "-1.5e-07", "1e", "+1", "--1", "0x10",
		"123456789012345678901234567890", "1.0e", "NaN", "1_0", " 1", "9007199254740993", "0.000001"}
	rng := rand.New(rand.NewPCG(7, 11))
	var gen func(depth int) any
	gen = func(depth int) any {
		switch k := rng.IntN(13); {
		case k == 0:
			return nil
		case k == 1:
			return rng.IntN(2) == 0
		case k <= 3:
			return strings[rng.IntN(len(strings))]
		case k <= 5:
			if rng.IntN(2) == 0 {
				return floats[rng.IntN(len(floats))]
			}
			return (rng.Float64() - 0.5) * math.Pow(10, float64(rng.IntN(60)-30))
		case k == 6:
			return []any{int64(-42), uint32(7), json.Number("12.50"), map[string]string{"<": ">"}, int(rng.Int64()), uint64(rng.Uint64()),
				int64(math.MinInt64), json.Number(numbers[rng.IntN(len(numbers))]), int32(5), float32(1.5)}[rng.IntN(10)]
		case k <= 9 && depth < 4:
			n := rng.IntN(5)
			if n == 0 && rng.IntN(3) == 0 {
				return map[string]any(nil)
			}
			m := make(map[string]any, n)
			for range n {
				m[strings[rng.IntN(len(strings))]] = gen(depth + 1)
			}
			return m
		case depth < 4:
			n := rng.IntN(5)
			if n == 0 && rng.IntN(3) == 0 {
				return []any(nil)
			}
			a := make([]any, n)
			for i := range a {
				a[i] = gen(depth + 1)
			}
			return a
		}
		return "leaf"
	}
	check := func(value any) {
		t.Helper()
		data, want := json.Marshal(value)
		size, err := encodedJSONSize(value)
		if (want == nil) != (err == nil) || (want != nil && want.Error() != err.Error()) {
			t.Fatalf("%#v: error %v, json.Marshal %v", value, err, want)
		}
		if want == nil && size != len(data) {
			t.Fatalf("%s: size %d, json.Marshal %d", data, size, len(data))
		}
	}
	for _, s := range strings {
		check(s)
	}
	for _, f := range floats {
		check(f)
		check(-f)
	}
	for _, n := range numbers {
		check(json.Number(n))
	}
	check(math.NaN())
	check(map[string]any{"x": []any{math.Inf(1)}})
	for range 20000 {
		check(gen(0))
	}
}
