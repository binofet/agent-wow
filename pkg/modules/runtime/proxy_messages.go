package modrt

import (
	"sync"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/dynamicpb"
)

// The client relays every module call. Decoding and re-encoding those
// messages reflectively is several times the cost of the generated code this
// binary already links for most module APIs, at over a hundred calls a second
// per body. A linked type is used only when its whole file, and every file it
// imports, is identical to the descriptor the module shipped; any difference
// keeps the reflective message, exactly as before. Wire and JSON output are
// the same either way.
var linkedMessages sync.Map // protoreflect.MessageDescriptor -> protoreflect.MessageType or nil

func newCallMessage(d protoreflect.MessageDescriptor) proto.Message {
	if cached, ok := linkedMessages.Load(d); ok {
		if t, _ := cached.(protoreflect.MessageType); t != nil {
			return t.New().Interface()
		}
		return dynamicpb.NewMessage(d)
	}
	var linked protoreflect.MessageType
	if t, err := protoregistry.GlobalTypes.FindMessageByName(d.FullName()); err == nil && sameDescriptorFile(d.ParentFile(), t.Descriptor().ParentFile(), map[string]bool{}) {
		linked = t
	}
	linkedMessages.Store(d, linked)
	if linked != nil {
		return linked.New().Interface()
	}
	return dynamicpb.NewMessage(d)
}

func sameDescriptorFile(a, b protoreflect.FileDescriptor, seen map[string]bool) bool {
	if a == b || seen[a.Path()] {
		return true
	}
	seen[a.Path()] = true
	left, right := protodesc.ToFileDescriptorProto(a), protodesc.ToFileDescriptorProto(b)
	left.SourceCodeInfo, right.SourceCodeInfo = nil, nil
	if !proto.Equal(left, right) {
		return false
	}
	imports, other := a.Imports(), b.Imports()
	for i := 0; i < imports.Len(); i++ {
		if !sameDescriptorFile(imports.Get(i).FileDescriptor, other.Get(i).FileDescriptor, seen) {
			return false
		}
	}
	return true
}
