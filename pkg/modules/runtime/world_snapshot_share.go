package modrt

import (
	"context"
	"sync"
	"time"

	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"google.golang.org/protobuf/types/known/anypb"
)

// One empty-request buddy-world Snapshot is shared between the modules that
// read it within worldSnapshotShareFor, as long as the world could not have
// changed in between. A live body made about 43 of these reads a second
// (buddy-actions 29, inventory, loot, trade and professions the rest) against
// about 6.5 packets: most of them fetched an identical reply.
//
// The world in buddy-world changes only by a packet delivered to it or a
// relayed call to it, and the client relays every one of those, so the client
// keeps a generation that it bumps:
//   - when a realm packet is queued, and again after buddy-world has applied it;
//   - after any buddy-world call other than Snapshot returns;
//   - before and after the client writes any packet to the realm (a press).
//
// A kept reply is served only while the generation is the one read before it
// was fetched, so "press, then read" or "packet, then read" always fetches. A
// reply can differ from a fresh one only in values extrapolated by time
// (positions along a spline), by at most the bound. Filtered Snapshots and
// every other read are relayed as before.
var worldSnapshotShareFor = 50 * time.Millisecond

const worldSnapshotPath = "/warcraftbuddy.world.v1.BuddyWorld/Snapshot"

type worldSnapshotShare struct {
	mu         sync.Mutex
	generation uint64
	kept       *keptWorldSnapshot
	fetching   *worldSnapshotFetch
	served     uint64 // replies served without a module call (tests, status)
}

type keptWorldSnapshot struct {
	inst       *instance
	generation uint64
	at         time.Time
	answer     *anypb.Any
}

type worldSnapshotFetch struct {
	inst       *instance
	generation uint64
	done       chan struct{}
	answer     *anypb.Any
	err        error
}

// worldChanged records that the world buddy-world reports may have changed.
func (m *Manager) worldChanged() {
	s := &m.worldShare
	s.mu.Lock()
	s.generation++
	s.kept = nil
	s.mu.Unlock()
}

// worldChangingWrites makes every packet the client writes for this session
// a possible world change: a press can change what buddy-world reports once
// the realm answers, so a read after it never gets a reply kept from before.
func (m *Manager) worldChangingWrites(session modsession.Session) modsession.Session {
	if write := session.SendPacket; write != nil {
		session.SendPacket = func(ctx context.Context, op uint32, payload []byte) error {
			m.worldChanged()
			defer m.worldChanged()
			return write(ctx, op, payload)
		}
	}
	return session
}

// sharedWorldSnapshot answers an empty Snapshot from a reply kept or being
// fetched in the same world generation, or fetches one with fetch.
func (m *Manager) sharedWorldSnapshot(ctx context.Context, inst *instance, fetch func() (*anypb.Any, error)) (*modv1.InvokeModuleResponse, error) {
	s := &m.worldShare
	s.mu.Lock()
	if k := s.kept; k != nil && k.inst == inst && k.generation == s.generation && time.Since(k.at) < worldSnapshotShareFor {
		s.served++
		s.mu.Unlock()
		return &modv1.InvokeModuleResponse{Result: k.answer}, nil
	}
	if f := s.fetching; f != nil && f.inst == inst && f.generation == s.generation {
		s.mu.Unlock()
		select {
		case <-f.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if f.err == nil {
			s.mu.Lock()
			s.served++
			s.mu.Unlock()
			return &modv1.InvokeModuleResponse{Result: f.answer}, nil
		}
		// The shared fetch failed; this read makes its own.
		answer, err := fetch()
		if err != nil {
			return nil, err
		}
		return &modv1.InvokeModuleResponse{Result: answer}, nil
	}
	f := &worldSnapshotFetch{inst: inst, generation: s.generation, done: make(chan struct{})}
	s.fetching = f
	s.mu.Unlock()
	started := time.Now() // the age counts from the request, not the answer

	f.answer, f.err = fetch()
	s.mu.Lock()
	if s.fetching == f {
		s.fetching = nil
	}
	if f.err == nil && s.generation == f.generation {
		s.kept = &keptWorldSnapshot{inst: inst, generation: f.generation, at: started, answer: f.answer}
	}
	s.mu.Unlock()
	close(f.done)
	if f.err != nil {
		return nil, f.err
	}
	return &modv1.InvokeModuleResponse{Result: f.answer}, nil
}
