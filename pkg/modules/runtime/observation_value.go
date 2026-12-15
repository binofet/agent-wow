package modrt

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
)

// observationValue converts a module's answer into the same Go value that
// json.Unmarshal(protojson.Marshal(message, EmitUnpopulated)) produces, without
// the JSON text in between. A policy reads an observation four times a second,
// and the text round trip was most of a held client's CPU.
//
// The rules are protojson's: JSON field names, unpopulated fields as their
// zero value or null, real oneof members only when set, 64-bit integers as
// decimal strings, enums by name (unknown numbers as numbers), bytes as
// base64, NaN and infinities as strings, float32 values at float32 precision.
// Well-known types and extensions keep protojson's own encoding.
func observationValue(message protoreflect.Message, resolver observationResolver) (map[string]any, error) {
	value, err := observationConverter{resolver}.message(message)
	if err != nil {
		return nil, err
	}
	object, ok := value.(map[string]any)
	if !ok {
		return nil, errors.New("policy observation is not a JSON object")
	}
	return object, nil
}

// observationResolver is what protojson needs to write an Any.
type observationResolver interface {
	protoregistry.ExtensionTypeResolver
	protoregistry.MessageTypeResolver
}

type observationConverter struct{ resolver observationResolver }

func (c observationConverter) message(message protoreflect.Message) (any, error) {
	descriptor := message.Descriptor()
	if descriptor.FullName().Parent() == "google.protobuf" || descriptor.ExtensionRanges().Len() > 0 {
		return c.protojson(message)
	}
	fields := descriptor.Fields()
	out := make(map[string]any, fields.Len())
	for i := 0; i < fields.Len(); i++ {
		field := fields.Get(i)
		populated := message.Has(field)
		if !populated && field.ContainingOneof() != nil {
			continue // an unset oneof member, real or synthetic, is not written
		}
		if !populated && field.HasPresence() {
			out[field.JSONName()] = nil
			continue
		}
		value, err := c.field(message.Get(field), field)
		if err != nil {
			return nil, err
		}
		out[field.JSONName()] = value
	}
	return out, nil
}

func (c observationConverter) field(value protoreflect.Value, field protoreflect.FieldDescriptor) (any, error) {
	switch {
	case field.IsList():
		list := value.List()
		out := make([]any, list.Len())
		for i := range out {
			item, err := c.singular(list.Get(i), field)
			if err != nil {
				return nil, err
			}
			out[i] = item
		}
		return out, nil
	case field.IsMap():
		entries := value.Map()
		out := make(map[string]any, entries.Len())
		var err error
		entries.Range(func(key protoreflect.MapKey, item protoreflect.Value) bool {
			var converted any
			if converted, err = c.singular(item, field.MapValue()); err == nil {
				out[key.String()] = converted
			}
			return err == nil
		})
		return out, err
	default:
		return c.singular(value, field)
	}
}

func (c observationConverter) singular(value protoreflect.Value, field protoreflect.FieldDescriptor) (any, error) {
	switch field.Kind() {
	case protoreflect.BoolKind:
		return value.Bool(), nil
	case protoreflect.StringKind:
		text := value.String()
		if !utf8.ValidString(text) {
			return nil, errors.New("field " + string(field.FullName()) + " contains invalid UTF-8")
		}
		return text, nil
	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind:
		return float64(value.Int()), nil
	case protoreflect.Uint32Kind, protoreflect.Fixed32Kind:
		return float64(value.Uint()), nil
	case protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
		return strconv.FormatInt(value.Int(), 10), nil
	case protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		return strconv.FormatUint(value.Uint(), 10), nil
	case protoreflect.FloatKind:
		return observationFloat(value.Float(), 32), nil
	case protoreflect.DoubleKind:
		return observationFloat(value.Float(), 64), nil
	case protoreflect.BytesKind:
		return base64.StdEncoding.EncodeToString(value.Bytes()), nil
	case protoreflect.EnumKind:
		if field.Enum().FullName() == "google.protobuf.NullValue" {
			return nil, nil
		}
		if named := field.Enum().Values().ByNumber(value.Enum()); named != nil {
			return string(named.Name()), nil
		}
		return float64(value.Enum()), nil
	case protoreflect.MessageKind, protoreflect.GroupKind:
		return c.message(value.Message())
	}
	return nil, errors.New("field " + string(field.FullName()) + " has an unknown kind")
}

// observationFloat is the number JSON decoding reads back from protojson's
// shortest text for the value at its declared precision.
func observationFloat(number float64, bits int) any {
	switch {
	case math.IsNaN(number):
		return "NaN"
	case math.IsInf(number, 1):
		return "Infinity"
	case math.IsInf(number, -1):
		return "-Infinity"
	case bits == 64:
		return number
	}
	parsed, _ := strconv.ParseFloat(strconv.FormatFloat(number, 'g', -1, 32), 64)
	return parsed
}

// protojson is the original text round trip, kept for well-known types and
// messages that can carry extensions, whose JSON forms are special.
func (c observationConverter) protojson(message protoreflect.Message) (any, error) {
	body, err := protojson.MarshalOptions{Resolver: c.resolver, EmitUnpopulated: true}.Marshal(message.Interface())
	if err != nil {
		return nil, err
	}
	var out any
	err = json.Unmarshal(body, &out)
	return out, err
}
