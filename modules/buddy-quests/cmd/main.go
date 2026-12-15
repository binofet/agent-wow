package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"syscall"

	buddyquests "github.com/agent-wow/agent-wow/modules/buddy-quests"
	questsv1 "github.com/agent-wow/agent-wow/modules/buddy-quests/api"
	"github.com/agent-wow/agent-wow/pkg/buddyidentity"
	"github.com/agent-wow/agent-wow/pkg/modules/profiling"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
	defer profiling.Serve()()
	moduleSocket, sessionSocket := os.Getenv("AGENT_WOW_MODULE_SOCKET"), os.Getenv("AGENT_WOW_SESSION_SOCKET")
	sessionID := os.Getenv("AGENT_WOW_SESSION_ID")
	// Same owner identity as buddy-world/buddy-actions: BUDDY_OWNER_GUID when
	// set, otherwise the companion default; zero in independent mode.
	identity, err := buddyidentity.FromEnvironment()
	if moduleSocket == "" || sessionSocket == "" || sessionID == "" || err != nil || uint32(identity.SelfGUID) == 0 {
		return errors.New("session-owned sockets, session ID and player identity are required")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	listener, err := net.Listen("unix", moduleSocket)
	if err != nil {
		return err
	}
	defer listener.Close()
	if err := os.Chmod(moduleSocket, 0666); err != nil {
		return err
	}
	connection, err := grpc.NewClient("unix://"+sessionSocket, grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithDisableRetry(), grpc.WithDefaultCallOptions(grpc.MaxRetryRPCBufferSize(0)))
	if err != nil {
		return err
	}
	defer connection.Close()
	server := grpc.NewServer()
	var service *buddyquests.Service
	if identity.Independent() {
		service = buddyquests.NewIndependentService(modv1.NewSessionClient(connection), sessionID, identity.SelfGUID)
	} else if service, err = buddyquests.NewServiceWithOwner(modv1.NewSessionClient(connection), sessionID, identity.SelfGUID, identity.OwnerGUID); err != nil {
		return err
	}
	questsv1.RegisterBuddyQuestsServer(server, service)
	readiness := health.NewServer()
	grpc_health_v1.RegisterHealthServer(server, readiness)
	readiness.SetServingStatus("", grpc_health_v1.HealthCheckResponse_SERVING)
	go func() { <-ctx.Done(); readiness.Shutdown(); server.Stop() }()
	err = server.Serve(listener)
	if errors.Is(err, grpc.ErrServerStopped) {
		return nil
	}
	return err
}
