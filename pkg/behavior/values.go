package behavior

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"unicode/utf8"

	lua "github.com/yuin/gopher-lua"
)

// Lua numbers are float64. Require larger integral identities (including GUIDs)
// as strings instead of silently rounding them across the policy boundary.
const maxExactInteger = 1<<53 - 1

type budget struct {
	nodes, bytes, depth  int
	nodeLimit, byteLimit int
	ctx                  context.Context
}

func (b *budget) take(s string) error {
	b.nodes++
	b.bytes += len(s)
	limit := b.nodeLimit
	if limit == 0 {
		limit = MaxNodes
	}
	byteLimit := b.byteLimit
	if byteLimit == 0 {
		byteLimit = MaxJSONBytes
	}
	if b.nodes > limit || b.bytes > byteLimit || b.depth > MaxDepth {
		return errors.New("policy value exceeds node, byte or depth bounds")
	}
	if !utf8.ValidString(s) {
		return errors.New("policy strings must be valid UTF-8")
	}
	if b.ctx != nil {
		return b.ctx.Err()
	}
	return nil
}

func jsonSize(value any) error {
	return boundedJSONSize(value, MaxJSONBytes)
}

func boundedJSONSize(value any, maxBytes int) error {
	size, err := encodedJSONSize(value)
	if err != nil {
		return err
	}
	if size > maxBytes {
		return errors.New("policy JSON exceeds byte bound")
	}
	return nil
}

// encodedJSONSize is len(json.Marshal(value)) without building the JSON. It
// counts the policy value shapes (objects, arrays, strings, float64, bools and
// null) itself and asks json.Marshal for anything else, including a string
// with control characters or invalid UTF-8 and a NaN or infinite number, so
// the size and any error are exactly json.Marshal's.
func encodedJSONSize(value any) (int, error) {
	if size, err := countJSONSize(value); err == nil {
		return size, nil
	}
	// Report exactly json.Marshal's error, which for an object names the
	// first bad member in sorted key order.
	data, err := json.Marshal(value)
	return len(data), err
}

func countJSONSize(value any) (int, error) {
	switch v := value.(type) {
	case nil:
		return 4, nil
	case bool:
		if v {
			return 4, nil
		}
		return 5, nil
	case string:
		if n, ok := plainJSONStringSize(v); ok {
			return n, nil
		}
	case float64:
		if !math.IsNaN(v) && !math.IsInf(v, 0) {
			return jsonFloatSize(v), nil
		}
	case json.Number:
		// Events are decoded with UseNumber. json.Marshal writes a valid
		// number as is and an empty one as 0; it rejects anything else.
		if v == "" {
			return 1, nil
		}
		if validJSONNumber(string(v)) {
			return len(v), nil
		}
	case int:
		return len(strconv.AppendInt(make([]byte, 0, 24), int64(v), 10)), nil
	case int64:
		return len(strconv.AppendInt(make([]byte, 0, 24), v, 10)), nil
	case uint64:
		return len(strconv.AppendUint(make([]byte, 0, 24), v, 10)), nil
	case uint32:
		return len(strconv.AppendUint(make([]byte, 0, 24), uint64(v), 10)), nil
	case map[string]any:
		if v == nil {
			return 4, nil
		}
		size := 2 + max(len(v)-1, 0)
		for key, item := range v {
			keySize, err := countJSONSize(key)
			if err != nil {
				return 0, err
			}
			itemSize, err := countJSONSize(item)
			if err != nil {
				return 0, err
			}
			size += keySize + 1 + itemSize
		}
		return size, nil
	case []any:
		if v == nil {
			return 4, nil
		}
		size := 2 + max(len(v)-1, 0)
		for _, item := range v {
			itemSize, err := countJSONSize(item)
			if err != nil {
				return 0, err
			}
			size += itemSize
		}
		return size, nil
	}
	data, err := json.Marshal(value)
	return len(data), err
}

// plainJSONStringSize sizes a valid UTF-8 string with no control characters
// as json.Marshal writes it: quotes, \" and \\, HTML-safe \u003c-style
// escapes for <, > and &, and \u2028 and \u2029.
func plainJSONStringSize(s string) (int, bool) {
	size := 2 + len(s)
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c < 0x20:
			return 0, false
		case c == '"' || c == '\\':
			size++
		case c == '<' || c == '>' || c == '&':
			size += 5
		case c == 0xE2 && i+2 < len(s) && s[i+1] == 0x80 && (s[i+2] == 0xA8 || s[i+2] == 0xA9):
			size += 3
		}
	}
	if !utf8.ValidString(s) {
		return 0, false
	}
	return size, true
}

// jsonFloatSize is the length of encoding/json's text for a finite float64.
func jsonFloatSize(f float64) int {
	var buf [32]byte
	abs, format := math.Abs(f), byte('f')
	if abs != 0 && (abs < 1e-6 || abs >= 1e21) {
		format = 'e'
	}
	b := strconv.AppendFloat(buf[:0], f, format, -1, 64)
	if format == 'e' {
		// json writes e-07 as e-7.
		if n := len(b); n >= 4 && b[n-4] == 'e' && b[n-3] == '-' && b[n-2] == '0' {
			return n - 1
		}
	}
	return len(b)
}

func validateInput(input map[string]any) error {
	// Conversion with no VM validates the entire input before running Lua.
	if _, err := toLua(nil, input, &budget{nodeLimit: MaxInputNodes}); err != nil {
		return err
	}
	return jsonSize(input)
}

func toLua(L *lua.LState, value any, b *budget) (lua.LValue, error) {
	if err := b.take(""); err != nil {
		return nil, err
	}
	number := func(n float64) (lua.LValue, error) {
		if math.IsNaN(n) || math.IsInf(n, 0) || math.Abs(n) > maxExactInteger {
			return nil, errors.New("policy number is nonfinite or outside exact JSON integer range; use a string")
		}
		return lua.LNumber(n), nil
	}
	var table *lua.LTable
	switch v := value.(type) {
	case nil:
		return lua.LNil, nil
	case bool:
		return lua.LBool(v), nil
	case string:
		if err := b.take(v); err != nil {
			return nil, err
		}
		return lua.LString(v), nil
	case float64:
		return number(v)
	case float32:
		return number(float64(v))
	case int:
		return number(float64(v))
	case int64:
		return number(float64(v))
	case int32:
		return number(float64(v))
	case uint:
		return number(float64(v))
	case uint64:
		return number(float64(v))
	case uint32:
		return number(float64(v))
	case json.Number:
		n, err := v.Float64()
		if err != nil {
			return nil, err
		}
		return number(n)
	case map[string]any:
		if L != nil {
			// The pinned Lua table normally starts at capacity 32. Give
			// smaller observed rows an exact hint; larger rows still grow.
			table = L.CreateTable(0, min(len(v), 32))
		}
		b.depth++
		defer func() { b.depth-- }()
		for k, child := range v {
			if err := b.take(k); err != nil {
				return nil, err
			}
			converted, err := toLua(L, child, b)
			if err != nil {
				return nil, err
			}
			if table != nil {
				table.RawSetString(k, converted)
			}
		}
	case []any:
		if L != nil {
			table = L.CreateTable(min(len(v), 32), 0)
		}
		b.depth++
		defer func() { b.depth-- }()
		for i, child := range v {
			if child == nil {
				return nil, errors.New("null array elements cannot be represented faithfully in Lua")
			}
			converted, err := toLua(L, child, b)
			if err != nil {
				return nil, err
			}
			if table != nil {
				table.RawSetInt(i+1, converted)
			}
		}
	default:
		return nil, fmt.Errorf("unsupported policy input type %T", value)
	}
	return table, nil
}

func fromLua(value lua.LValue, b *budget, path map[*lua.LTable]bool, depth int) (any, error) {
	b.depth = depth
	if err := b.take(""); err != nil {
		return nil, err
	}
	switch v := value.(type) {
	case *lua.LNilType:
		return nil, nil
	case lua.LBool:
		return bool(v), nil
	case lua.LString:
		if err := b.take(string(v)); err != nil {
			return nil, err
		}
		return string(v), nil
	case lua.LNumber:
		n := float64(v)
		if math.IsNaN(n) || math.IsInf(n, 0) || math.Abs(n) > maxExactInteger {
			return nil, errors.New("policy output number is nonfinite or outside exact integer range")
		}
		return n, nil
	case *lua.LTable:
		if path[v] {
			return nil, errors.New("cyclic policy output")
		}
		path[v] = true
		defer delete(path, v)
		object, array := map[string]any{}, map[int]any{}
		key := lua.LValue(lua.LNil)
		for {
			k, child := v.Next(key)
			if k == lua.LNil {
				break
			}
			key = k
			converted, err := fromLua(child, b, path, depth+1)
			if err != nil {
				return nil, err
			}
			switch k := k.(type) {
			case lua.LString:
				if err := b.take(string(k)); err != nil {
					return nil, err
				}
				object[string(k)] = converted
			case lua.LNumber:
				n := float64(k)
				if math.IsNaN(n) || n < 1 || n > MaxNodes || math.Trunc(n) != n {
					return nil, errors.New("policy array keys must be bounded positive integers")
				}
				array[int(n)] = converted
			default:
				return nil, errors.New("policy table keys must be strings or contiguous array indices")
			}
		}
		if len(array) == 0 {
			return object, nil
		}
		if len(object) != 0 {
			return nil, errors.New("mixed policy object/array table")
		}
		out := make([]any, len(array))
		for i := range out {
			var ok bool
			if out[i], ok = array[i+1]; !ok {
				return nil, errors.New("sparse policy array")
			}
		}
		return out, nil
	default:
		return nil, fmt.Errorf("unsupported policy output type %s", value.Type())
	}
}

// Persistent sessions carry world snapshots and checkpoints, independently of
// the small stateless evaluator. Their memory budget is configured at startup.
func sessionValueNodes(bytes int) int { return max(MaxInputNodes, bytes/16) }
func validateSessionInput(input map[string]any, bytes int) error {
	_, err := encodeSessionInput(input, bytes)
	return err
}

// encodeSessionInput validates a session value and returns its JSON encoding,
// which is what the byte bound measures.
func encodeSessionInput(input map[string]any, bytes int) ([]byte, error) {
	if _, err := toLua(nil, input, &budget{nodeLimit: sessionValueNodes(bytes), byteLimit: bytes}); err != nil {
		return nil, err
	}
	data, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	if len(data) > bytes {
		return nil, errors.New("policy JSON exceeds byte bound")
	}
	return data, nil
}

// validJSONNumber is the JSON number grammar json.Marshal checks a
// json.Number against: -?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?
func validJSONNumber(s string) bool {
	i := 0
	if i < len(s) && s[i] == '-' {
		i++
	}
	digits := func() int {
		start := i
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		return i - start
	}
	switch {
	case i < len(s) && s[i] == '0':
		i++
	case digits() == 0:
		return false
	}
	if i < len(s) && s[i] == '.' {
		i++
		if digits() == 0 {
			return false
		}
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		i++
		if i < len(s) && (s[i] == '+' || s[i] == '-') {
			i++
		}
		if digits() == 0 {
			return false
		}
	}
	return i == len(s)
}
