package modrt

import (
	"context"
	"encoding/binary"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/internal/modulefixture"
	moddisc "github.com/agent-wow/agent-wow/pkg/modules/discovery"
	modtest "github.com/agent-wow/agent-wow/pkg/modules/internal/testutil"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
)

func shortPacketDeadlines(t *testing.T, slow, limit time.Duration) {
	oldSlow, oldLimit := packetSlow, packetLimit
	packetSlow, packetLimit = slow, limit
	t.Cleanup(func() { packetSlow, packetLimit = oldSlow, oldLimit })
}

func startPacketModule(t *testing.T, handle func(context.Context, *modv1.WorldPacket) error) *Manager {
	t.Helper()
	root := t.TempDir()
	modtest.WriteModule(t, root, "worker", "")
	registry, err := moddisc.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	m := New(registry, &fixtureRunner{configure: func(_ string, s *modulefixture.Service) { s.Packet = handle }}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := m.Start(ctx, modsession.Session{SendPacket: func(context.Context, uint32, []byte) error { return nil }, Clock: func() uint32 { return 1 }}); err != nil {
		t.Fatal(err)
	}
	return m
}

// A module whose packet handler waits on its own slow work (Elspeth and
// Corwick, 14 Dec: buddy-actions held its lock through navigation planning)
// keeps its session. Every packet arrives once, in order, and the late ones
// are counted instead of ending the client.
func TestSlowPacketHandlerKeepsTheSessionAndTheOrder(t *testing.T) {
	shortPacketDeadlines(t, 50*time.Millisecond, 10*time.Second)
	var mu sync.Mutex
	var delivered []uint32
	m := startPacketModule(t, func(_ context.Context, p *modv1.WorldPacket) error {
		value := binary.LittleEndian.Uint32(p.Payload)
		if value%2 == 0 {
			time.Sleep(150 * time.Millisecond) // three times the slow threshold
		}
		mu.Lock()
		delivered = append(delivered, value)
		mu.Unlock()
		return nil
	})
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})
	payload := make([]byte, 4)
	for i := range 6 {
		binary.LittleEndian.PutUint32(payload, uint32(i))
		if err := m.Publish(0x236, payload); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := m.FlushPackets(ctx); err != nil {
		t.Fatal("a slow packet ended the session:", err)
	}
	if err := m.Err(); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(delivered) != 6 {
		t.Fatal("packets lost or repeated", delivered)
	}
	for i, value := range delivered {
		if value != uint32(i) {
			t.Fatal("packets out of order", delivered)
		}
	}
	if slow := m.SlowPackets(); slow != 3 {
		t.Fatal("slow deliveries counted", slow)
	}
}

// A module that never answers still ends the session, at the hard limit.
func TestPacketHandlerThatNeverAnswersEndsTheSession(t *testing.T) {
	shortPacketDeadlines(t, 20*time.Millisecond, 200*time.Millisecond)
	m := startPacketModule(t, func(ctx context.Context, _ *modv1.WorldPacket) error {
		<-ctx.Done()
		return ctx.Err()
	})
	t.Cleanup(func() { _ = m.Close() })
	if err := m.Publish(0x236, []byte{1, 0, 0, 0}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-m.done:
	case <-time.After(5 * time.Second):
		t.Fatal("a module that never answered kept the session")
	}
	if err := m.Err(); err == nil || !errors.Is(err, context.DeadlineExceeded) && !containsDeadline(err) {
		t.Fatal("session ended for another reason", err)
	}
}

func containsDeadline(err error) bool {
	return strings.Contains(err.Error(), "DeadlineExceeded") || strings.Contains(err.Error(), "deadline exceeded")
}
