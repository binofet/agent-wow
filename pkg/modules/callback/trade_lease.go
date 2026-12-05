package modcb

import (
	"context"

	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/types/known/emptypb"
)

const TradeLeaseService = "agentwow.trade.v1.InteractionGuard"
const tradeLeaseMethod = "/" + TradeLeaseService + "/Send"
const tradeLeaseKey = "agentwow-trade-lease"

func WithTradeLease(ctx context.Context, token string) context.Context {
	return metadata.AppendToOutgoingContext(ctx, tradeLeaseKey, token)
}

func IncomingTradeLease(ctx context.Context) string {
	values := metadata.ValueFromIncomingContext(ctx, tradeLeaseKey)
	if len(values) != 1 || len(values[0]) != 32 {
		return ""
	}
	return values[0]
}

// This private Actions method uses the existing packet type. The original
// Trade executor owns the request, its terms, and its transport receipt.
type TradeLeaseGuard interface {
	SendUnderTradeLease(context.Context, *modv1.SendPacketRequest) (*emptypb.Empty, error)
}

func RegisterTradeLeaseGuard(server *grpc.Server, guard TradeLeaseGuard) {
	server.RegisterService(&grpc.ServiceDesc{
		ServiceName: TradeLeaseService,
		HandlerType: (*TradeLeaseGuard)(nil),
		Methods:     []grpc.MethodDesc{{MethodName: "Send", Handler: receiveTradeLease}},
	}, guard)
}

func receiveTradeLease(service any, ctx context.Context, decode func(any) error, intercept grpc.UnaryServerInterceptor) (any, error) {
	request := new(modv1.SendPacketRequest)
	if err := decode(request); err != nil {
		return nil, err
	}
	guard := service.(TradeLeaseGuard)
	if intercept == nil {
		return guard.SendUnderTradeLease(ctx, request)
	}
	return intercept(ctx, request, &grpc.UnaryServerInfo{Server: service, FullMethod: tradeLeaseMethod}, func(ctx context.Context, req any) (any, error) {
		return guard.SendUnderTradeLease(ctx, req.(*modv1.SendPacketRequest))
	})
}

func SendUnderTradeLease(ctx context.Context, conn grpc.ClientConnInterface, frame *modv1.SendPacketRequest) error {
	return conn.Invoke(ctx, tradeLeaseMethod, frame, &emptypb.Empty{})
}
