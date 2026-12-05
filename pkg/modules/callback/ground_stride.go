package modcb

import (
	"context"
	"encoding/binary"
	"math"

	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
)

const groundStrideKey = "agentwow-ground-stride-bin"

// The witness accompanies the same ordinary SendPacket call as its physical
// frame. It is optional geometry, not a movement request or write permission.
func WithGroundStride(ctx context.Context, scope *modv1.TransportScope, stride movementinfo.GroundStride) context.Context {
	if scope == nil {
		return ctx
	}
	scopeWire, err := proto.Marshal(scope)
	if err != nil || len(scopeWire) == 0 || len(scopeWire) > 512 {
		return ctx
	}
	wire := binary.LittleEndian.AppendUint32([]byte(stride.End.Wire()), math.Float32bits(stride.Speed))
	wire = append(wire, scopeWire...)
	return metadata.AppendToOutgoingContext(ctx, groundStrideKey, string(wire))
}

func IncomingGroundStride(ctx context.Context) (movementinfo.GroundStride, *modv1.TransportScope, bool) {
	values := metadata.ValueFromIncomingContext(ctx, groundStrideKey)
	if len(values) != 1 || len(values[0]) <= 16 || len(values[0]) > 16+512 {
		return movementinfo.GroundStride{}, nil, false
	}
	wire := values[0]
	end, ok := movementinfo.ReadFollowPosition(wire[:12])
	var scope modv1.TransportScope
	if !ok || proto.Unmarshal([]byte(wire[16:]), &scope) != nil {
		return movementinfo.GroundStride{}, nil, false
	}
	return movementinfo.GroundStride{End: end, Speed: math.Float32frombits(binary.LittleEndian.Uint32([]byte(wire[12:16])))}, &scope, true
}
