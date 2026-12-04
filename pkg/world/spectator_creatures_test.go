package world

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/internal/observercapture"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func spectatorCreatureCreate(guid uint64, objectType byte, entry uint32) []byte {
	le := binary.LittleEndian
	block := append([]byte{3}, scopePackedGUID(guid)...)
	block = le.AppendUint16(append(block, objectType), 0x40)
	for _, coordinate := range []float32{4, 5, 6, .5} {
		block = le.AppendUint32(block, math.Float32bits(coordinate))
	}
	if entry == 0 {
		return append(block, 0)
	}
	block = le.AppendUint32(append(block, 1), 1<<0|1<<3)
	block = le.AppendUint32(block, uint32(guid))
	return le.AppendUint32(block, entry)
}

func spectatorCreatureUpdate(blocks ...[]byte) []byte {
	body := binary.LittleEndian.AppendUint32(nil, uint32(len(blocks)))
	for _, block := range blocks {
		body = append(body, block...)
	}
	return body
}

func spectatorCreatureReply(entry uint32) []byte {
	p := binary.LittleEndian.AppendUint32(nil, entry)
	p = append(p, "Observed creature\x00\x00\x00\x00Subname\x00Icon\x00"...)
	tail := make([]byte, 77)
	binary.LittleEndian.PutUint32(tail[4:], 7)
	binary.LittleEndian.PutUint32(tail[40:], math.Float32bits(1))
	binary.LittleEndian.PutUint32(tail[44:], math.Float32bits(1))
	return append(p, tail...)
}

func TestSpectatorCreatureQueryUsesObservedSocketAndKeepsRawReply(t *testing.T) {
	const guid = uint64(0xf13000022b000001)
	const entry = 555
	create := spectatorCreatureCreate(guid, 3, entry)
	reply := spectatorCreatureReply(entry)
	wantRequest := []byte{0x2b, 2, 0, 0, 1, 0, 0, 0x2b, 2, 0, 0x30, 0xf1}

	for _, mode := range []string{"live", "legacy", "none"} {
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "capture.ndjson")
			updates := compressedBodyUpdates(t, create, spectatorCreatureCreate(guid+1, 3, entry))
			ready := make(chan struct{})
			conn := peerConnection(t, func(p *testPeer) {
				p.expect(opcode.CMSGPlayerLogin)
				p.send(opcode.SMSGLoginVerifyWorld, positionBody(1, 1, 2, 3, .5))
				// Visibility can arrive before the time-sync gate permits writes.
				p.send(opcode.SMSGCompressedUpdateObject, updates)
				p.sync(5)
				if mode == "live" {
					if got := p.expect(opcode.CMSGCreatureQuery); !bytes.Equal(got, wantRequest) {
						t.Errorf("creature query body %x, want %x", got, wantRequest)
					}
					p.send(opcode.SMSGCreatureQueryResponse, reply)
					p.send(opcode.SMSGUpdateObject, spectatorCreatureUpdate(create))
				}
				// A duplicate query, or any query when live capture is disabled,
				// would reach this socket after the next pacing interval.
				if err := p.conn.SetReadDeadline(time.Now().Add(2 * spectatorCreatureSpacing)); err != nil {
					t.Error(err)
				}
				op, payload, err := p.read()
				var timeout net.Error
				if !errors.As(err, &timeout) || !timeout.Timeout() {
					t.Errorf("unexpected client packet 0x%x %x or socket error %v", op, payload, err)
				}
				if err := p.conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
					t.Error(err)
				}
				close(ready)
				p.expect(opcode.CMSGLogoutRequest)
				p.send(opcode.SMSGLogoutResponse, make([]byte, 5))
				p.send(opcode.SMSGLogoutComplete, nil)
				p.closed()
			})
			opts := Options{}
			switch mode {
			case "live":
				opts.ObserverLiveCapturePath = path
			case "legacy":
				opts.ObserverCapturePath = path
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			s, err := enter(ctx, conn, Realm{1, "Test"}, Character{99, "Mira"}, nil, quietTimings(), opts)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close() })
			select {
			case <-ready:
			case <-ctx.Done():
				t.Fatal("fixture did not reach logout", ctx.Err())
			}
			if err := s.Logout(ctx); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			if mode != "live" {
				return
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			lines := bytes.Split(bytes.TrimSpace(data), []byte{'\n'})
			if len(lines) != 7 || string(lines[6]) != `{"complete":true}` {
				t.Fatalf("unexpected capture row sequence: %s", data)
			}
			for i, want := range []struct {
				line    int
				opcode  uint32
				payload []byte
			}{
				{2, opcode.SMSGCompressedUpdateObject, updates},
				{4, opcode.SMSGCreatureQueryResponse, reply},
				{5, opcode.SMSGUpdateObject, spectatorCreatureUpdate(create)},
			} {
				var row struct {
					Direction string
					Opcode    uint32
					Payload   []byte
					Sequence  int
				}
				if err := json.Unmarshal(lines[want.line], &row); err != nil || row.Sequence != want.line ||
					row.Direction != "server" || row.Opcode != want.opcode || !bytes.Equal(row.Payload, want.payload) {
					t.Errorf("row %d = %+v (%v), want opcode 0x%x with original body", i, row, err, want.opcode)
				}
			}
		})
	}
}

func TestSpectatorCreatureQueryRetiresPendingOnRefusedLogout(t *testing.T) {
	const guid = uint64(0xf13000022b000001)
	const entry = 555
	queued, quiet := make(chan struct{}), make(chan struct{})
	conn := peerConnection(t, func(p *testPeer) {
		p.login()
		p.send(opcode.SMSGUpdateObject, spectatorCreatureUpdate(spectatorCreatureCreate(guid, 3, entry)))
		p.expect(opcode.CMSGCreatureQuery)
		p.send(opcode.SMSGUpdateObject, spectatorCreatureUpdate(spectatorCreatureCreate(guid+1, 3, entry+1)))
		p.sync(6) // The second CREATE has reached the owner, behind the outstanding query.
		close(queued)
		p.expect(opcode.CMSGLogoutRequest)
		p.send(opcode.SMSGLogoutResponse, []byte{1, 0, 0, 0, 0})
		p.send(opcode.SMSGCreatureQueryResponse, binary.LittleEndian.AppendUint32(nil, entry|1<<31))
		if err := p.conn.SetReadDeadline(time.Now().Add(2 * spectatorCreatureSpacing)); err != nil {
			t.Error(err)
		}
		op, payload, err := p.read()
		var timeout net.Error
		if !errors.As(err, &timeout) || !timeout.Timeout() {
			t.Errorf("stale creature write after refused logout: opcode 0x%x, body %x, error %v", op, payload, err)
		}
		close(quiet)
		p.closed()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	path := filepath.Join(t.TempDir(), "capture.ndjson")
	s, err := enter(ctx, conn, Realm{1, "Test"}, Character{99, "Mira"}, nil, quietTimings(), Options{ObserverLiveCapturePath: path})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	select {
	case <-queued:
	case <-ctx.Done():
		t.Fatal("fixture did not queue second sighting", ctx.Err())
	}
	var refused *LogoutError
	if err := s.Logout(ctx); !errors.As(err, &refused) || refused.Reason != 1 || s.Snapshot().Status != InWorld {
		t.Fatalf("expected a refused logout and continuing session, got %v", err)
	}
	select {
	case <-quiet:
	case <-ctx.Done():
		t.Fatal("fixture did not verify silence after refusal", ctx.Err())
	}
}

func TestSpectatorCreatureSightingsRequireCurrentExplicitCreate(t *testing.T) {
	const self = 99
	const guid = uint64(0xf13000022b000001)
	const entry = 555
	r, err := observercapture.CreateLive(filepath.Join(t.TempDir(), "capture"), self, "Mira", "session", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Finish(false) })
	worldEntry := positionBody(1, 1, 2, 3, .5)
	r.Server(opcode.SMSGLoginVerifyWorld, worldEntry)
	e := &engine{
		phase:     InWorld,
		s:         &Session{capture: r, state: State{Character: Character{GUID: self}}, ctx: context.Background()},
		transport: transportScopeState{scope: &modv1.TransportScope{SelfGuid: self, VisitBound: true, VisitRevision: 1, MapId: 1}},
	}
	q := &e.spectatorCreatures
	scope := e.transport.scope
	create := spectatorCreatureCreate(guid, 3, entry)
	// The second GUID byte is zero and must be omitted from the packed form.
	noncanonical := append([]byte{create[0], create[1] | 2, create[2], 0}, create[3:]...)
	values := append([]byte{0}, scopePackedGUID(guid)...)
	values = binary.LittleEndian.AppendUint32(append(values, 1), 1<<3)
	values = binary.LittleEndian.AppendUint32(values, entry+1)
	remove := append(binary.LittleEndian.AppendUint64(nil, guid), 0)
	outOfRange := append([]byte{4, 1, 0, 0, 0}, scopePackedGUID(guid)...)
	observe := func(blocks ...[]byte) {
		e.observeSpectatorCreatures(opcode.SMSGUpdateObject, spectatorCreatureUpdate(blocks...))
	}
	pending := func(want int) {
		t.Helper()
		if len(q.pending) != want {
			t.Fatalf("pending sightings = %v, want %d", q.pending, want)
		}
	}
	observe(values, noncanonical, spectatorCreatureCreate(guid, 3, 0), spectatorCreatureCreate(guid, 5, entry),
		spectatorCreatureCreate(0xf14000022b000001, 3, entry), spectatorCreatureCreate(guid, 3, 0x1000000))
	pending(0)
	observe(create, values)
	pending(0)
	observe(create, outOfRange)
	pending(0)
	observe(create)
	e.observeSpectatorCreatures(opcode.SMSGDestroyObject, remove)
	pending(0)
	observe(create)
	e.observeSpectatorCreatures(opcode.SMSGUpdateObject, []byte{1, 0, 0, 0, 4})
	pending(0)
	observe(create)
	pending(1)
	scope.VisitBound = false
	e.observeSpectatorCreatures(opcode.SMSGTransferPending, nil)
	observe(create)
	pending(0)
	scope.VisitRevision++ // Same map, new visit.
	scope.VisitBound = true
	observe(create)
	pending(1)
	if q.visit != scope.VisitRevision {
		t.Fatalf("sighting kept visit %d instead of %d", q.visit, scope.VisitRevision)
	}
	r.Server(opcode.SMSGLoginVerifyWorld, worldEntry) // Repeat login terminates the recorder.
	if _, canWrite := e.spectatorCreatureDelay(time.Now()); canWrite {
		t.Fatal("terminal recording still permits creature queries")
	}
}

func TestSpectatorCreaturePacingAndBounds(t *testing.T) {
	const self = 99
	now := time.Now()
	r, err := observercapture.CreateLive(filepath.Join(t.TempDir(), "capture"), self, "Mira", "session", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Finish(false) })
	r.Server(opcode.SMSGLoginVerifyWorld, positionBody(1, 1, 2, 3, .5))
	e := &engine{
		phase:     InWorld,
		s:         &Session{capture: r, state: State{Character: Character{GUID: self}}, ctx: context.Background()},
		transport: transportScopeState{scope: &modv1.TransportScope{SelfGuid: self, VisitBound: true, VisitRevision: 1}},
	}
	q := &e.spectatorCreatures
	blocks := make([][]byte, maxSpectatorCreatureSightings+1)
	for i := range blocks {
		blocks[i] = spectatorCreatureCreate(0xf130000000000001+uint64(i), 3, uint32(i+1))
	}
	e.observeSpectatorCreatures(opcode.SMSGUpdateObject, spectatorCreatureUpdate(blocks...))
	if len(q.pending) != maxSpectatorCreatureSightings {
		t.Fatalf("queued %d sightings", len(q.pending))
	}
	q.inFlight = maxSpectatorCreatureSightings + 2
	q.nextWrite, q.replyUntil = now.Add(spectatorCreatureSpacing), now.Add(spectatorCreatureReplyWait)
	notFound := binary.LittleEndian.AppendUint32(nil, q.inFlight|1<<31)
	q.observeReply(append(bytes.Clone(notFound), 0))
	q.observeReply(binary.LittleEndian.AppendUint32(nil, (q.inFlight+1)|1<<31))
	q.observeReply(binary.LittleEndian.AppendUint32(nil, q.inFlight))
	if delay, ok := e.spectatorCreatureDelay(now); !ok || delay != spectatorCreatureReplyWait {
		t.Fatalf("malformed or unrelated response released the outstanding query: %v %v", delay, ok)
	}
	if delay, ok := e.spectatorCreatureDelay(now.Add(spectatorCreatureReplyWait)); !ok || delay > 0 {
		t.Fatalf("response timeout did not permit next query: %v %v", delay, ok)
	}
	q.observeReply(notFound)
	if delay, ok := e.spectatorCreatureDelay(now); !ok || delay != spectatorCreatureSpacing {
		t.Fatalf("exact missing response should retain minimum pacing: %v %v", delay, ok)
	}
	q.observeReply(spectatorCreatureReply(1))
	if len(q.pending) != maxSpectatorCreatureSightings-1 || len(q.handled) != 1 {
		t.Fatal("a valid existing reply did not satisfy the corresponding pending sighting")
	}
	for entry := uint32(2); entry <= maxSpectatorCreatureEntries; entry++ {
		q.handleEntry(entry)
	}
	e.observeSpectatorCreatures(opcode.SMSGUpdateObject, spectatorCreatureUpdate(spectatorCreatureCreate(0xf130000002000001, 3, maxSpectatorCreatureEntries+1)))
	if len(q.pending) != 0 || len(q.handled) != maxSpectatorCreatureEntries {
		t.Fatalf("candidate admitted after visit budget: pending=%d handled=%d", len(q.pending), len(q.handled))
	}
}
