package modrt

import (
	"google.golang.org/grpc/encoding"
	grpcproto "google.golang.org/grpc/encoding/proto"
	"google.golang.org/grpc/mem"
	"google.golang.org/protobuf/types/known/anypb"
)

// forwardAnswer carries a module's answer to another module without decoding
// it in the host. The host only routes such a call: the caller decodes the
// answer from the Any anyway. Decoding it here and encoding it again for the
// Any cost more CPU than anything else in a held client's module callbacks.
//
// It is a per-call codec. Requests are encoded exactly as by gRPC's proto
// codec. An answer's wire bytes are kept as received and the result message
// is left untouched. A call that the host answers itself never reaches the
// codec, so received reports whether the bytes belong to this call.
type forwardAnswer struct {
	raw      []byte
	received bool
}

func (f *forwardAnswer) Name() string { return grpcproto.Name }

func (f *forwardAnswer) Marshal(v any) (mem.BufferSlice, error) {
	return encoding.GetCodecV2(grpcproto.Name).Marshal(v)
}

func (f *forwardAnswer) Unmarshal(data mem.BufferSlice, _ any) error {
	f.raw, f.received = data.Materialize(), true
	return nil
}

// any returns the answer as an Any of the method's output type, with the
// bytes the module sent.
func (f *forwardAnswer) any(typeURL string) *anypb.Any {
	return &anypb.Any{TypeUrl: typeURL, Value: f.raw}
}
