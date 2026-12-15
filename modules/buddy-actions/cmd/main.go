package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	buddyactions "github.com/agent-wow/agent-wow/modules/buddy-actions"
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/buddyidentity"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	"github.com/agent-wow/agent-wow/pkg/modules/profiling"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/protobuf/types/known/emptypb"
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
	if moduleSocket == "" || sessionSocket == "" || sessionID == "" || len(sessionID) > 128 {
		return errors.New("session-owned module/session sockets and bounded session ID are required")
	}
	identity, err := buddyidentity.FromEnvironment()
	if err != nil {
		return err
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
	var service *buddyactions.Service
	if identity.Independent() {
		service = buddyactions.NewIndependentService(modv1.NewSessionClient(connection), identity.SelfGUID, sessionID)
	} else {
		service, err = buddyactions.NewServiceWithOwner(modv1.NewSessionClient(connection), identity.SelfGUID, identity.OwnerGUID, sessionID)
		if err != nil {
			return err
		}
	}
	if value := os.Getenv("BUDDY_HOST_HEALING_OWNED"); value != "" {
		owned, err := strconv.ParseBool(value)
		if err != nil {
			return errors.New("BUDDY_HOST_HEALING_OWNED must be true or false")
		}
		if owned {
			service.UseHostStandingHealing()
		}
	}
	if os.Getenv(modcb.FollowPolicyCallbackEnv) == "true" {
		service.UseHostFollowPolicy()
	}
	if os.Getenv(modcb.StarterSpellPolicyCallbackEnv) == "true" {
		service.UseHostStarterSpellPolicy()
	}
	if value := os.Getenv("BUDDY_HOST_SELF_MANA_OWNED"); value != "" {
		owned, err := strconv.ParseBool(value)
		if err != nil {
			return errors.New("BUDDY_HOST_SELF_MANA_OWNED must be true or false")
		}
		if owned {
			service.UseHostSelfMana()
		}
	}
	if value := os.Getenv("BUDDY_HOST_ENCOUNTER_OWNED"); value != "" {
		owned, err := strconv.ParseBool(value)
		if err != nil {
			return errors.New("BUDDY_HOST_ENCOUNTER_OWNED must be true or false")
		}
		if owned {
			if err := service.UseHostEncounterWriter(os.Getenv(modcb.PolicyEncounterKeyEnv)); err != nil {
				return err
			}
		}
	}
	service.SetNavigationDataDir(os.Getenv("BUDDY_NAV_DATA_DIR"))
	if value := os.Getenv("BUDDY_DUNGEON_TRACE_MAP"); value != "" {
		const destination = "/var/lib/buddy-dungeon-trace"
		var err error
		if value == "auto" {
			err = service.EnableAutomaticDungeonTrace(destination)
		} else {
			mapID, parseErr := strconv.ParseUint(value, 10, 32)
			if parseErr != nil || mapID == 0 {
				return errors.New("dungeon trace needs auto or a nonzero map ID")
			}
			err = service.EnableDungeonTrace(destination, uint32(mapID))
		}
		if err != nil {
			return err
		}
		defer func() {
			stop, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			service.FlushDungeonTrace(stop)
		}()
	}

	server := grpc.NewServer()
	actionsv1.RegisterBuddyActionsServer(server, service)
	actionsv1.RegisterOwnedItemInteractionGuardServer(server, service)
	actionsv1.RegisterBuddyGossipServer(server, service)
	modcb.RegisterEncounterLeaseServer(server, service)
	modcb.RegisterTradeLeaseGuard(server, service)
	readiness := health.NewServer()
	grpc_health_v1.RegisterHealthServer(server, readiness)
	readiness.SetServingStatus("", grpc_health_v1.HealthCheckResponse_SERVING)
	readiness.SetServingStatus(modcb.TradeLeaseService, grpc_health_v1.HealthCheckResponse_SERVING)
	readiness.SetServingStatus(actionsv1.OwnedItemInteractionGuard_ServiceDesc.ServiceName, grpc_health_v1.HealthCheckResponse_SERVING)
	readiness.SetServingStatus(modcb.PolicySpellService, grpc_health_v1.HealthCheckResponse_SERVING)
	readiness.SetServingStatus(modcb.PolicyHostileSpellService, grpc_health_v1.HealthCheckResponse_SERVING)
	readiness.SetServingStatus(modcb.PolicyMeleeService, grpc_health_v1.HealthCheckResponse_SERVING)
	readiness.SetServingStatus(modcb.PolicySupportSpellService, grpc_health_v1.HealthCheckResponse_SERVING)
	go service.Run(ctx)
	go func() {
		<-ctx.Done()
		readiness.Shutdown()
		stop, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, _ = service.BeforeLogout(stop, &emptypb.Empty{})
		server.Stop()
	}()
	err = server.Serve(listener)
	if errors.Is(err, grpc.ErrServerStopped) {
		return nil
	}
	return err
}
