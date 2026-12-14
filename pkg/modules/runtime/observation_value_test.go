package modrt

import (
	"encoding/json"
	"math"
	"math/rand/v2"
	"path/filepath"
	"reflect"
	"testing"

	moddisc "github.com/agent-wow/agent-wow/pkg/modules/discovery"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"
	"google.golang.org/protobuf/types/known/structpb"
)

// The observation map must be exactly what the protojson text decoded to,
// for every answer of every module: filled, partly filled and empty, as the
// generated type and as a dynamic message.
func TestObservationValueMatchesProtojsonText(t *testing.T) {
	registry, err := moddisc.Load(filepath.Join("..", "..", "..", "modules"))
	if err != nil {
		t.Fatal(err)
	}
	random := rand.New(rand.NewPCG(7, 11))
	checked := 0
	for _, name := range registry.Order() {
		definition, _ := registry.Lookup(name)
		for alias := range definition.Manifest().RPC {
			method, _ := definition.RPC(alias)
			output := method.Descriptor().Output()
			for round := 0; round < 12; round++ {
				for _, message := range []proto.Message{newCallMessage(output), dynamicpb.NewMessage(output)} {
					if round > 0 {
						fillObservation(random, message.ProtoReflect(), 0, round%3 == 0)
					}
					want := protojsonObservation(t, message, definition.Types())
					got, err := observationValue(message.ProtoReflect(), definition.Types())
					if err != nil {
						t.Fatalf("%s.%s: %v", name, alias, err)
					}
					if !reflect.DeepEqual(got, want) {
						g, _ := json.Marshal(got)
						w, _ := json.Marshal(want)
						t.Fatalf("%s.%s round %d differs\n got %s\nwant %s", name, alias, round, g, w)
					}
					checked++
				}
			}
		}
	}
	if checked < 100 {
		t.Fatalf("only %d answers checked", checked)
	}
}

func TestObservationValueRefusesInvalidUTF8LikeProtojson(t *testing.T) {
	field := (&structpb.Value{}).ProtoReflect().Descriptor().Fields().ByName("string_value")
	if _, err := (observationConverter{}).singular(protoreflect.ValueOfString("\xff"), field); err == nil {
		t.Fatal("invalid UTF-8 was converted")
	}
}

func protojsonObservation(t *testing.T, message proto.Message, types *dynamicpb.Types) map[string]any {
	t.Helper()
	body, err := protojson.MarshalOptions{Resolver: types, EmitUnpopulated: true}.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

var observationStrings = []string{"", "a", "Grukmar", "<b>&\"quoted\"\\", "Æþelríc · 雪", " line", "\x00nul"}

var observationFloats = []float64{0, math.Copysign(0, -1), 0.1, -2.5, 1e-7, 3.4028234e38, 1e21, 123456.789,
	math.NaN(), math.Inf(1), math.Inf(-1), math.SmallestNonzeroFloat32, 1.0 / 3}

// fillObservation sets fields of every kind, leaving some unset, picking one
// member of each oneof, and using unknown enum numbers now and then.
func fillObservation(random *rand.Rand, message protoreflect.Message, depth int, sparse bool) {
	descriptor := message.Descriptor()
	if descriptor.FullName() == "google.protobuf.Struct" || descriptor.FullName() == "google.protobuf.Value" ||
		descriptor.FullName() == "google.protobuf.ListValue" {
		value, _ := structpb.NewStruct(map[string]any{"name": "x", "count": 3.5, "flag": true, "list": []any{"a", 1.0}, "none": nil})
		if descriptor.FullName() == "google.protobuf.Struct" {
			wire, _ := proto.Marshal(value)
			if err := (proto.UnmarshalOptions{Merge: true}).Unmarshal(wire, message.Interface()); err != nil {
				panic(err)
			}
		}
		return
	}
	fields := descriptor.Fields()
	for i := 0; i < fields.Len(); i++ {
		field := fields.Get(i)
		if sparse && random.IntN(2) == 0 || depth > 4 && field.Kind() == protoreflect.MessageKind {
			continue
		}
		if oneof := field.ContainingOneof(); oneof != nil && !oneof.IsSynthetic() && random.IntN(oneof.Fields().Len()) != 0 {
			continue
		}
		switch {
		case field.IsList():
			list := message.Mutable(field).List()
			for n := random.IntN(4); n > 0; n-- {
				if field.Kind() == protoreflect.MessageKind {
					item := list.NewElement()
					fillObservation(random, item.Message(), depth+1, sparse)
					list.Append(item)
				} else {
					list.Append(observationScalar(random, field))
				}
			}
		case field.IsMap():
			entries := message.Mutable(field).Map()
			for n := random.IntN(4); n > 0; n-- {
				key := observationScalar(random, field.MapKey()).MapKey()
				if field.MapValue().Kind() == protoreflect.MessageKind {
					item := entries.NewValue()
					fillObservation(random, item.Message(), depth+1, sparse)
					entries.Set(key, item)
				} else {
					entries.Set(key, observationScalar(random, field.MapValue()))
				}
			}
		case field.Kind() == protoreflect.MessageKind || field.Kind() == protoreflect.GroupKind:
			fillObservation(random, message.Mutable(field).Message(), depth+1, sparse)
		default:
			message.Set(field, observationScalar(random, field))
		}
	}
}

func observationScalar(random *rand.Rand, field protoreflect.FieldDescriptor) protoreflect.Value {
	switch field.Kind() {
	case protoreflect.BoolKind:
		return protoreflect.ValueOfBool(random.IntN(2) == 0)
	case protoreflect.StringKind:
		return protoreflect.ValueOfString(observationStrings[random.IntN(len(observationStrings))])
	case protoreflect.BytesKind:
		return protoreflect.ValueOfBytes([]byte(observationStrings[random.IntN(len(observationStrings))]))
	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind:
		return protoreflect.ValueOfInt32([]int32{0, -1, 7, math.MaxInt32, math.MinInt32}[random.IntN(5)])
	case protoreflect.Uint32Kind, protoreflect.Fixed32Kind:
		return protoreflect.ValueOfUint32([]uint32{0, 1, 4096, math.MaxUint32}[random.IntN(4)])
	case protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
		return protoreflect.ValueOfInt64([]int64{0, -3, 1 << 53, math.MaxInt64, math.MinInt64}[random.IntN(5)])
	case protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		return protoreflect.ValueOfUint64([]uint64{0, 9, 1<<53 + 1, 0x4000000000000123, math.MaxUint64}[random.IntN(5)])
	case protoreflect.FloatKind:
		return protoreflect.ValueOfFloat32(float32(observationFloats[random.IntN(len(observationFloats))]))
	case protoreflect.DoubleKind:
		return protoreflect.ValueOfFloat64(observationFloats[random.IntN(len(observationFloats))])
	case protoreflect.EnumKind:
		values := field.Enum().Values()
		if random.IntN(5) == 0 {
			return protoreflect.ValueOfEnum(protoreflect.EnumNumber(9999))
		}
		return protoreflect.ValueOfEnum(values.Get(random.IntN(values.Len())).Number())
	}
	panic("unexpected kind " + field.Kind().String())
}
