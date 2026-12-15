package behavior

import (
	"bytes"
	"encoding/json"
	"math"
	"strconv"
	"unicode/utf8"
)

// detachJSONValue returns the value that encoding/json would give for value
// after json.Marshal and a decode with UseNumber, without the text: a copy
// that shares nothing with the caller. Every number becomes the json.Number
// encoding/json writes, strings and keys are coerced to valid UTF-8 the way
// json.Marshal does (one U+FFFD per invalid byte), and a nil map or slice
// becomes nil. The input must already have passed toLua's validation; a type
// it does not handle here is round-tripped through encoding/json.
//
// Session events used to be detached by exactly that round trip. On a live
// encounter observation it was about two thirds of the cost of handing the
// observation to Lua (14 December 2026).
func detachJSONValue(value any) (any, error) {
	switch v := value.(type) {
	case nil:
		return nil, nil
	case bool:
		return v, nil
	case string:
		return jsonString(v), nil
	case json.Number:
		if v == "" {
			return json.Number("0"), nil // json.Marshal writes an empty Number as 0
		}
		return v, nil
	case float64:
		return jsonFloatNumber(v, 64)
	case float32:
		return jsonFloatNumber(float64(v), 32)
	case int:
		return json.Number(strconv.FormatInt(int64(v), 10)), nil
	case int64:
		return json.Number(strconv.FormatInt(v, 10)), nil
	case int32:
		return json.Number(strconv.FormatInt(int64(v), 10)), nil
	case uint:
		return json.Number(strconv.FormatUint(uint64(v), 10)), nil
	case uint64:
		return json.Number(strconv.FormatUint(v, 10)), nil
	case uint32:
		return json.Number(strconv.FormatUint(uint64(v), 10)), nil
	case map[string]any:
		if v == nil {
			return nil, nil
		}
		// json.Marshal coerces keys to valid UTF-8 and writes them in the
		// order of the original strings; the decoder keeps the last of equal
		// written keys. So of keys that coerce alike, the greatest original wins.
		var winner map[string]string
		for key := range v {
			if written := jsonString(key); written != key || winner != nil {
				if winner == nil {
					winner = make(map[string]string, len(v))
					for earlier := range v {
						w := jsonString(earlier)
						if current, seen := winner[w]; !seen || earlier > current {
							winner[w] = earlier
						}
					}
				}
				break
			}
		}
		out := make(map[string]any, len(v))
		for key, child := range v {
			written := key
			if winner != nil {
				if written = jsonString(key); winner[written] != key {
					continue
				}
			}
			detached, err := detachJSONValue(child)
			if err != nil {
				return nil, err
			}
			out[written] = detached
		}
		return out, nil
	case []any:
		if v == nil {
			return nil, nil
		}
		out := make([]any, len(v))
		for i, child := range v {
			detached, err := detachJSONValue(child)
			if err != nil {
				return nil, err
			}
			out[i] = detached
		}
		return out, nil
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var out any
	return out, decoder.Decode(&out)
}

// jsonString is a string as json.Marshal then json.Unmarshal give it back.
func jsonString(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	out := make([]byte, 0, len(s)+8)
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			out = utf8.AppendRune(out, utf8.RuneError)
		} else {
			out = append(out, s[i:i+size]...)
		}
		i += size
	}
	return string(out)
}

// jsonFloatNumber is the json.Number encoding/json writes for a float.
func jsonFloatNumber(f float64, bits int) (any, error) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		_, err := json.Marshal(f)
		return nil, err
	}
	abs, format := math.Abs(f), byte('f')
	if abs != 0 {
		if bits == 64 && (abs < 1e-6 || abs >= 1e21) || bits == 32 && (float32(abs) < 1e-6 || float32(abs) >= 1e21) {
			format = 'e'
		}
	}
	b := strconv.AppendFloat(make([]byte, 0, 24), f, format, -1, bits)
	if format == 'e' {
		// json writes e-07 as e-7.
		if n := len(b); n >= 4 && b[n-4] == 'e' && b[n-3] == '-' && b[n-2] == '0' {
			b[n-2] = b[n-1]
			b = b[:n-1]
		}
	}
	return json.Number(b), nil
}
