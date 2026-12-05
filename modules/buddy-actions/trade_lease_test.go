package buddyactions

import (
	"context"
	"errors"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

type tradeLeaseSocket struct {
	sessionAPI
	write func(context.Context, *modv1.SendPacketRequest) (*emptypb.Empty, error)
}

func (p *tradeLeaseSocket) SendPacket(ctx context.Context, q *modv1.SendPacketRequest, opts ...grpc.CallOption) (*emptypb.Empty, error) {
	if q.Opcode == opcode.CMSGSetTradeGold {
		return p.write(ctx, q)
	}
	return p.sessionAPI.SendPacket(ctx, q, opts...)
}

func TestTradeGuardHoldsOriginalLeaseThroughPhysicalWrite(t *testing.T) {
	for _, mode := range []string{"concurrent release", "partial", "expired", "wrong token", "untrusted host", "wrong visit"} {
		t.Run(mode, func(t *testing.T) {
			s, f, _ := rig(t)
			s.now = time.Now
			f.world.VisitRevision = 1
			if _, err := s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGLoginVerifyWorld, Payload: make([]byte, 20)}); err != nil {
				t.Fatal(err)
			}
			state(t, s)
			lease, err := s.AcquireInteraction(context.Background(), &actionsv1.InteractionRequest{Owner: "trade", LeaseMs: 30000})
			if err != nil {
				t.Fatal(err)
			}
			if err := s.UseHostEncounterWriter(testEncounterKey); err != nil {
				t.Fatal(err)
			}
			proof := modcb.PartyGiftWindow{World: 14, Windows: 3, Partner: 27}
			scope := &modv1.TransportScope{ConnectionId: "fixture", SelfGuid: 1, VisitRevision: 1, VisitBound: true, MotionRevision: 3}
			frame := &modv1.SendPacketRequest{Opcode: opcode.CMSGSetTradeGold, Payload: []byte{7, 0, 0, 0}, TransportScope: scope}
			until := s.interactionUntil
			token, key, visit := lease.Token, testEncounterKey, uint64(1)
			switch mode {
			case "expired":
				s.interactionUntil = time.Now().Add(-time.Second)
			case "wrong token":
				token = "abcdef0123456789abcdef0123456789"
			case "untrusted host":
				key = ""
			case "wrong visit":
				visit = 2
			}
			call := proof.WithWindow(modcb.WithTradeLease(modcb.WithPolicyEncounterAccess(context.Background(), key, visit), token))
			md, _ := metadata.FromOutgoingContext(call)
			released := make(chan error, 1)
			partial := errors.New("original write may have entered")
			writes := 0
			s.session = &tradeLeaseSocket{sessionAPI: f, write: func(c context.Context, q *modv1.SendPacketRequest) (*emptypb.Empty, error) {
				writes++
				if s.mu.TryLock() {
					s.mu.Unlock()
					t.Fatal("physical write lost interaction mutex")
				}
				deadline, ok := c.Deadline()
				if !ok || deadline.After(until) || !time.Now().Before(deadline) || !proto.Equal(q, frame) {
					t.Fatal("changed original frame or lease deadline", deadline)
				}
				md, _ := metadata.FromOutgoingContext(c)
				sent, valid, _ := modcb.IncomingPartyGift(metadata.NewIncomingContext(c, md))
				if !valid || sent != proof {
					t.Fatal("different physical window", sent)
				}
				if mode == "partial" {
					return nil, partial
				}
				if mode == "concurrent release" {
					started := make(chan struct{})
					go func() {
						close(started)
						_, e := s.ReleaseInteraction(context.Background(), &actionsv1.InteractionRelease{Owner: "trade", Token: lease.Token})
						released <- e
					}()
					<-started
					select {
					case e := <-released:
						t.Fatalf("release completed during physical write: %v", e)
					default:
					}
				}
				return &emptypb.Empty{}, nil
			}}
			_, err = s.SendUnderTradeLease(metadata.NewIncomingContext(context.Background(), md), frame)
			switch mode {
			case "concurrent release":
				if err != nil || writes != 1 {
					t.Fatal(writes, err)
				}
				if err := <-released; err != nil {
					t.Fatal(err)
				}
				_, err = s.SendUnderTradeLease(metadata.NewIncomingContext(context.Background(), md), frame)
				if !modcb.PacketWasNotDispatched(err) || writes != 1 {
					t.Fatal("completed release granted another write", writes, err)
				}
			case "partial":
				if !errors.Is(err, partial) || modcb.PacketWasNotDispatched(err) || writes != 1 {
					t.Fatal("lost original uncertain result", writes, err)
				}
			default:
				if !modcb.PacketWasNotDispatched(err) || writes != 0 {
					t.Fatal("invalid lease or source physically wrote", writes, err)
				}
			}
		})
	}
}
