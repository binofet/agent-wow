package modrt

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	_ "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	_ "github.com/agent-wow/agent-wow/modules/buddy-inventory/api"
	_ "github.com/agent-wow/agent-wow/modules/buddy-loot/api"
	_ "github.com/agent-wow/agent-wow/modules/buddy-party/api"
	_ "github.com/agent-wow/agent-wow/modules/buddy-trade/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	moddisc "github.com/agent-wow/agent-wow/pkg/modules/discovery"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
)

func shippedMethod(t testing.TB, full string) moddisc.Method {
	t.Helper()
	registry, err := moddisc.Load(filepath.Join("..", "..", "..", "modules"))
	if err != nil {
		t.Fatal(err)
	}
	name, alias, _ := strings.Cut(full, ".")
	definition, ok := registry.Lookup(name)
	if !ok {
		t.Fatal("no module", name)
	}
	found, ok := definition.RPC(alias)
	if !ok {
		t.Fatal("no method", full)
	}
	return found
}

// The hot relayed reads must get this binary's generated code. A descriptor
// regenerated for a module without its Go code would silently fall back to
// the reflective path and its cost; this names that drift.
func TestRelayedCallsUseLinkedTypesForShippedDescriptors(t *testing.T) {
	for _, full := range []string{"buddy-world.snapshot", "buddy-actions.status", "buddy-actions.encounter_observation",
		"buddy-actions.spell_toolkit", "buddy-party.state", "buddy-inventory.state", "buddy-loot.state", "buddy-trade.state"} {
		md := shippedMethod(t, full)
		for _, d := range []protoreflect.MessageDescriptor{md.Descriptor().Input(), md.Descriptor().Output()} {
			if _, reflective := newCallMessage(d).(*dynamicpb.Message); reflective {
				t.Errorf("%s: %s is relayed reflectively; shipped descriptor differs from the linked code", full, d.FullName())
			}
		}
	}
}

func TestRelayedCallKeepsReflectiveMessageWhenDescriptorDiffers(t *testing.T) {
	shipped := shippedMethod(t, "buddy-world.snapshot").Descriptor().Output()
	file := protodesc.ToFileDescriptorProto(shipped.ParentFile())
	for _, m := range file.MessageType {
		if m.GetName() == string(shipped.Name()) {
			m.Field = append(m.Field, &descriptorpb.FieldDescriptorProto{Name: proto.String("newer_fact"), JsonName: proto.String("newerFact"), Number: proto.Int32(19999),
				Type: descriptorpb.FieldDescriptorProto_TYPE_BOOL.Enum(), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum()})
		}
	}
	files, err := protodesc.NewFiles(&descriptorpb.FileDescriptorSet{File: append(importClosure(shipped.ParentFile(), map[string]bool{}), file)})
	if err != nil {
		t.Fatal(err)
	}
	found, err := files.FindDescriptorByName(shipped.FullName())
	if err != nil {
		t.Fatal(err)
	}
	newer := found.(protoreflect.MessageDescriptor)
	message, reflective := newCallMessage(newer).(*dynamicpb.Message)
	if !reflective {
		t.Fatal("a module descriptor newer than the linked code was decoded with the older linked type")
	}
	message.Set(newer.Fields().ByName("newer_fact"), protoreflect.ValueOfBool(true))
	if raw, err := protojson.Marshal(message); err != nil || string(raw) != `{"newerFact":true}` {
		t.Fatal("newer field lost", string(raw), err)
	}
}

func importClosure(f protoreflect.FileDescriptor, seen map[string]bool) []*descriptorpb.FileDescriptorProto {
	var out []*descriptorpb.FileDescriptorProto
	imports := f.Imports()
	for i := 0; i < imports.Len(); i++ {
		dep := imports.Get(i).FileDescriptor
		if seen[dep.Path()] {
			continue
		}
		seen[dep.Path()] = true
		out = append(append(out, importClosure(dep, seen)...), protodesc.ToFileDescriptorProto(dep))
	}
	return out
}

func relaySample() ([]byte, protoreflect.MessageDescriptor) {
	sample := &worldv1.SnapshotResponse{Self: &worldv1.PlayerState{Guid: 7, Present: true}, ObservedPackets: 9}
	for i := 0; i < 40; i++ {
		sample.NearbyCreatures = append(sample.NearbyCreatures, &worldv1.CreatureState{Guid: 0xF130000000000000 + uint64(i), Entry: uint32(11000 + i), Present: true})
	}
	wire, _ := proto.Marshal(sample)
	return wire, sample.ProtoReflect().Descriptor()
}

// Both paths must produce the same bytes and the same JSON.
func TestRelayedLinkedAndReflectiveMessagesEncodeIdentically(t *testing.T) {
	wire, _ := relaySample()
	shipped := shippedMethod(t, "buddy-world.snapshot").Descriptor().Output()
	linked, reflective := newCallMessage(shipped), dynamicpb.NewMessage(shipped)
	if _, ok := linked.(*dynamicpb.Message); ok {
		t.Fatal("fixture is not linked")
	}
	for _, m := range []proto.Message{linked, reflective} {
		if err := proto.Unmarshal(wire, m); err != nil {
			t.Fatal(err)
		}
	}
	deterministic := proto.MarshalOptions{Deterministic: true}
	a, _ := deterministic.Marshal(linked)
	b, _ := deterministic.Marshal(reflective)
	if string(a) != string(b) || len(a) == 0 {
		t.Fatal("wire differs between linked and reflective relays")
	}
	for _, defaults := range []bool{false, true} {
		options := protojson.MarshalOptions{EmitUnpopulated: defaults}
		x, _ := options.Marshal(linked)
		y, _ := options.Marshal(reflective)
		var left, right any
		if !jsonEqual(x, y, &left, &right) {
			t.Fatal("JSON differs between linked and reflective relays", defaults)
		}
	}
}

func BenchmarkRelayDecodeEncode(b *testing.B) {
	wire, _ := relaySample()
	shipped := shippedMethod(b, "buddy-world.snapshot").Descriptor().Output()
	for name, fresh := range map[string]func() proto.Message{
		"reflective": func() proto.Message { return dynamicpb.NewMessage(shipped) },
		"linked":     func() proto.Message { return newCallMessage(shipped) },
	} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				m := fresh()
				if err := proto.Unmarshal(wire, m); err != nil {
					b.Fatal(err)
				}
				if _, err := proto.Marshal(m); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func jsonEqual(x, y []byte, left, right *any) bool {
	return json.Unmarshal(x, left) == nil && json.Unmarshal(y, right) == nil && reflect.DeepEqual(*left, *right)
}
