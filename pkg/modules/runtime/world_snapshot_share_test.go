package modrt

import (
	"context"
	"net"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	moddisc "github.com/agent-wow/agent-wow/pkg/modules/discovery"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
)

// countingWorld answers each Snapshot with its own fetch number, so a reader
// can tell a shared reply from a fresh one.
type countingWorld struct {
	worldv1.UnimplementedBuddyWorldServer
	fetches atomic.Uint32
	hold    chan struct{} // when set, Snapshot waits for it
}

func (w *countingWorld) Snapshot(ctx context.Context, _ *worldv1.SnapshotRequest) (*worldv1.SnapshotResponse, error) {
	n := w.fetches.Add(1)
	if w.hold != nil {
		select {
		case <-w.hold:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return &worldv1.SnapshotResponse{LastOpcode: n}, nil
}

func worldShareManager(t *testing.T, world *countingWorld) *Manager {
	t.Helper()
	registry, err := moddisc.Load(filepath.Join("..", "..", "..", "modules"))
	if err != nil {
		t.Fatal(err)
	}
	m := New(registry, nil, nil)
	m.started = true
	for _, inst := range m.instances {
		inst.healthy = true
	}
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	worldv1.RegisterBuddyWorldServer(server, world)
	go server.Serve(listener)
	conn, err := grpc.NewClient("passthrough:///world-share", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }))
	if err != nil {
		t.Fatal(err)
	}
	m.instances["buddy-world"].conn = conn
	t.Cleanup(func() { _ = conn.Close(); server.Stop() })
	return m
}

func readWorld(t *testing.T, m *Manager, request proto.Message) uint32 {
	t.Helper()
	body, err := anypb.New(request)
	if err != nil {
		t.Fatal(err)
	}
	response, err := m.invokeModule(context.Background(), actionsModule, &modv1.InvokeModuleRequest{Module: "buddy-world", Method: "snapshot", Request: body})
	if err != nil {
		t.Fatal(err)
	}
	var answer worldv1.SnapshotResponse
	if err := response.GetResult().UnmarshalTo(&answer); err != nil {
		t.Fatal(err)
	}
	return answer.LastOpcode
}

func TestEmptyWorldSnapshotIsSharedOnlyWhileTheWorldCannotHaveChanged(t *testing.T) {
	world := &countingWorld{}
	m := worldShareManager(t, world)
	empty := &worldv1.SnapshotRequest{}
	expect := func(step string, got, want uint32) {
		t.Helper()
		if got != want {
			t.Fatalf("%s: reply from fetch %d, want %d", step, got, want)
		}
	}

	expect("first read", readWorld(t, m, empty), 1)
	expect("second read, nothing changed", readWorld(t, m, empty), 1)
	expect("a filtered read is relayed", readWorld(t, m, &worldv1.SnapshotRequest{CreatureGuid: 7}), 2)
	expect("the filtered read did not replace the shared reply", readWorld(t, m, empty), 1)

	// A realm packet: queued for buddy-world.
	if err := m.Publish(uint16(opcode.SMSGMonsterMove), []byte{1}); err != nil {
		t.Fatal(err)
	}
	expect("after a realm packet", readWorld(t, m, empty), 3)
	expect("and shared again", readWorld(t, m, empty), 3)

	// A press: the client writes a packet.
	var wrote atomic.Bool
	session := m.worldChangingWrites(modsession.Session{SendPacket: func(context.Context, uint32, []byte) error {
		wrote.Store(true)
		return nil
	}})
	if err := session.SendPacket(context.Background(), 0x12e, nil); err != nil || !wrote.Load() {
		t.Fatal("write not passed through", err)
	}
	expect("after a press", readWorld(t, m, empty), 4)

	// Any other relayed buddy-world call, even a failing one.
	inst, md, err := m.lookup("buddy-world", "complete_spline", false)
	if err != nil {
		t.Fatal(err)
	}
	_ = m.invoke(context.Background(), internalCall, actionsModule, "buddy-world", inst, md, newCallMessage(md.Descriptor().Input()), newCallMessage(md.Descriptor().Output()))
	expect("after a relayed world call", readWorld(t, m, empty), 5)

	// Age bound.
	old := worldSnapshotShareFor
	worldSnapshotShareFor = time.Millisecond
	defer func() { worldSnapshotShareFor = old }()
	time.Sleep(3 * time.Millisecond)
	expect("after the age bound", readWorld(t, m, empty), 6)
}

func TestConcurrentEmptyWorldSnapshotsShareOneFetch(t *testing.T) {
	world := &countingWorld{hold: make(chan struct{})}
	m := worldShareManager(t, world)
	const readers = 5
	answers := make(chan uint32, readers)
	var started sync.WaitGroup
	for range readers {
		started.Add(1)
		go func() {
			started.Done()
			answers <- readWorld(t, m, &worldv1.SnapshotRequest{})
		}()
	}
	started.Wait()
	for world.fetches.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond) // let the others join the fetch in flight
	close(world.hold)
	for range readers {
		if got := <-answers; got != 1 {
			t.Fatalf("a reader got fetch %d; concurrent reads should share fetch 1", got)
		}
	}
	if n := world.fetches.Load(); n != 1 {
		t.Fatalf("%d fetches for %d concurrent reads", n, readers)
	}
}
