package main

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"os"
	"reflect"
	"sync/atomic"
	"time"

	"github.com/agent-wow/agent-wow/internal/observercapture"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/worldconn"
)

const followPollInterval = 40 * time.Millisecond

// Live captures date their header before the first world packet, then flush
// every 50 ms. With file polling, even steady 120 ms strides can arrive
// 150–240 ms past the header clock. Play the entire observed stream on one
// fixed delay so those strides keep their cadence. Never rebase on a stall:
// older backlog and discontinuities must still place rather than predict.
const followPlayoutDelay = 250 * time.Millisecond

var (
	errObservedEnded              = errors.New("observed source session ended")
	errObservedIncomplete         = errors.New("observed source session ended with an incomplete packet prefix")
	errObservedWriterGone         = errors.New("observed source session ended without a terminal packet record")
	errObservedViewerDisconnected = errors.New("observed local viewer disconnected")
	errObservedSegment            = errors.New("observed capture continuation does not extend the same Core session")
)

// followCapture holds one open file for one Core session. Following a file
// never opens an upstream game transport or substitutes a scene snapshot.
type followCapture struct {
	path   string
	file   *os.File
	reader *bufio.Reader
	// segment numbers the open file; offsetUS rebases its local timeline onto
	// the first segment's, and lastUS stays segment-local.
	segment   int
	offsetUS  int64
	globalUS  int64
	character ViewCharacter
	pose      ViewPose
	startedAt time.Time
	session   string
	selection *observercapture.SyntheticSelection
	bootstrap []capturePacket
	sequence  uint64
	lastUS    int64
	readBytes int
	claimed   atomic.Bool
	party     *liveBuddy
	onEnd     func(error)
}

func openFollowCapture(ctx context.Context, path string, expected ViewCharacter, expectedSession string) (*followCapture, error) {
	if expected.GUID == 0 || expected.GUID>>48 != 0 || !validCharacterName(expected.Name) {
		return nil, errors.New("following a capture requires the expected character name and player GUID")
	}
	var file *os.File
	for {
		var err error
		file, err = openPrivateCapture(path)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if err := waitUntil(ctx, time.Now().Add(followPollInterval)); err != nil {
			return nil, err
		}
	}
	feed := &followCapture{path: path, file: file, reader: bufio.NewReader(file)}
	if err := feed.readBootstrap(ctx, expected, expectedSession); err != nil {
		_ = feed.close() // Bootstrap may already have moved to a continuation.
		return nil, err
	}
	return feed, nil
}

// openPrivateCapture opens one existing capture segment written by this user.
func openPrivateCapture(path string) (*os.File, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > captureBytes {
		return nil, errors.New("observed capture must be a private regular file of at most 64 MiB")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if opened, statErr := file.Stat(); statErr != nil || !os.SameFile(info, opened) ||
		!opened.Mode().IsRegular() || opened.Mode().Perm()&0077 != 0 || opened.Size() > captureBytes {
		_ = file.Close()
		return nil, errors.New("observed capture changed while opening")
	}
	return file, nil
}

func (f *followCapture) close() error { return f.file.Close() }

// continueSegment switches to the continuation the writer created before it
// linked the current segment. Its header must name the same Core session and
// character, the next segment number and a start no earlier than the last row.
func (f *followCapture) continueSegment(ctx context.Context, segment int) error {
	if segment != f.segment+1 {
		return errObservedSegment
	}
	file, err := openPrivateCapture(observercapture.LiveSegmentPath(f.path, segment))
	if err != nil {
		return fmt.Errorf("observed capture segment %d: %w", segment, err)
	}
	previous := f.file
	f.file, f.reader, f.readBytes = file, bufio.NewReader(file), 0
	_ = previous.Close()
	line, err := f.readLine(ctx)
	if err != nil {
		return err
	}
	var header struct {
		Format    string                              `json:"format"`
		Source    string                              `json:"source"`
		StartedAt time.Time                           `json:"startedAt"`
		SessionID string                              `json:"sessionId"`
		Segment   int                                 `json:"segment"`
		Selection *observercapture.SyntheticSelection `json:"selection"`
		Character struct {
			GUID uint64 `json:"guid,string"`
			Name string `json:"name"`
		} `json:"character"`
	}
	if err := decodeCaptureLine(line, &header); err != nil {
		return fmt.Errorf("observed capture segment %d header: %w", segment, err)
	}
	offset := header.StartedAt.Sub(f.startedAt).Microseconds()
	if header.Format != observercapture.LiveFormat || header.Source != observercapture.LiveSource ||
		header.Character.GUID != f.character.GUID || header.Character.Name != f.character.Name ||
		header.SessionID != f.session || !reflect.DeepEqual(header.Selection, f.selection) ||
		header.Segment != segment || header.StartedAt.IsZero() || offset < f.globalUS {
		return errObservedSegment
	}
	f.segment, f.offsetUS, f.lastUS = segment, offset, 0
	return nil
}

func (f *followCapture) readBootstrap(ctx context.Context, expected ViewCharacter, expectedSession string) error {
	line, err := f.readLine(ctx)
	if err != nil {
		return err
	}
	var header struct {
		Format    string                              `json:"format"`
		Source    string                              `json:"source"`
		StartedAt time.Time                           `json:"startedAt"`
		SessionID string                              `json:"sessionId"`
		Selection *observercapture.SyntheticSelection `json:"selection"`
		Character struct {
			GUID uint64 `json:"guid,string"`
			Name string `json:"name"`
		} `json:"character"`
	}
	if err := decodeCaptureLine(line, &header); err != nil {
		return fmt.Errorf("observed capture header: %w", err)
	}
	if header.Format != observercapture.LiveFormat || header.Source != observercapture.LiveSource ||
		header.Character.GUID != expected.GUID || header.Character.Name != expected.Name ||
		header.StartedAt.IsZero() || header.SessionID == "" ||
		(expectedSession != "" && header.SessionID != expectedSession) {
		return errors.New("observed capture does not identify the expected Core session and character")
	}
	f.startedAt, f.session = header.StartedAt, header.SessionID
	f.character = expected
	f.selection = header.Selection
	if selection := header.Selection; selection != nil {
		c := capture{GUID: expected.GUID, Name: expected.Name, Selection: selection}
		f.character, _ = c.selectionCharacter()
	}
	visit := followGroundGait{character: f.character}
	for {
		packet, err := f.next(ctx)
		if err != nil {
			return fmt.Errorf("observed capture has no complete character bootstrap: %w", err)
		}
		f.bootstrap = append(f.bootstrap, packet)
		if packet.Direction != "server" {
			continue
		}
		switch packet.Opcode {
		case opcode.SMSGLoginVerifyWorld, opcode.SMSGNewWorld, opcode.SMSGTransferPending:
			visit.resetVisit(packet)
			if visit.inVisit {
				f.pose = followWorldPose(packet.Payload)
			}
		case opcode.SMSGUpdateObject, opcode.SMSGCompressedUpdateObject:
			// Match stream readiness after the entire batch, including removals.
			if !visit.observeObjects(packet) {
				continue
			}
			if liveCharacterList(f.character, f.pose) == nil {
				return errors.New("observed capture has no valid character selection metadata")
			}
			return nil
		}
	}
}

// ReadSlice may return a fragment at temporary EOF while the Core's writer
// is still flushing. Keep that fragment and advance only after a newline.
func (f *followCapture) readLine(ctx context.Context) ([]byte, error) {
	var line []byte
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		part, err := f.reader.ReadSlice('\n')
		f.readBytes += len(part)
		if f.readBytes > captureBytes || len(line)+len(part) > 2*worldconn.MaxPacketSize {
			return nil, errors.New("observed capture exceeded its byte or record limit")
		}
		line = append(line, part...)
		switch err {
		case nil:
			return line[:len(line)-1], nil
		case bufio.ErrBufferFull:
		case io.EOF:
			if f.session != "" {
				closed, err := observercapture.LiveWriterClosed(f.file)
				if err != nil {
					return nil, err
				}
				if closed {
					// The writer may have flushed its final bytes between the
					// EOF and closing its file. Read those bytes before failing.
					if _, err := f.reader.Peek(1); err == nil {
						continue
					} else if !errors.Is(err, io.EOF) {
						return nil, err
					}
					return nil, errObservedWriterGone
				}
			}
			if err := waitUntil(ctx, time.Now().Add(followPollInterval)); err != nil {
				return nil, err
			}
		default:
			return nil, err
		}
	}
}

func (f *followCapture) next(ctx context.Context) (capturePacket, error) {
	line, err := f.readLine(ctx)
	if err != nil {
		return capturePacket{}, err
	}
	var row struct {
		capturePacket
		Complete     *bool `json:"complete"`
		Continuation *int  `json:"continuation"`
	}
	if err := decodeCaptureLine(line, &row); err != nil {
		return capturePacket{}, fmt.Errorf("observed capture record %d: %w", f.sequence+1, err)
	}
	p := row.capturePacket
	if row.Complete != nil && p.AtMS == nil && p.AtUS == nil && p.Sequence == 0 &&
		p.Direction == "" && p.Opcode == 0 && p.Payload == nil {
		if row.Continuation != nil {
			// A follower must start at segment 0 with its bootstrap; only the
			// incomplete end of a segment may name a continuation.
			if *row.Complete || f.session == "" || f.sequence == 0 {
				return capturePacket{}, errObservedSegment
			}
			if err := f.continueSegment(ctx, *row.Continuation); err != nil {
				return capturePacket{}, err
			}
			return f.next(ctx)
		}
		if *row.Complete {
			return capturePacket{}, errObservedEnded
		}
		return capturePacket{}, errObservedIncomplete
	}
	if row.Complete != nil || row.Continuation != nil || p.AtMS == nil || p.AtUS == nil || *p.AtUS < f.lastUS ||
		*p.AtMS != *p.AtUS/1000 || *p.AtMS > maxTimelineMS || p.Sequence != f.sequence+1 ||
		len(p.Payload) > worldconn.MaxPacketSize-2 ||
		(f.sequence == 0) != (p.Direction == "server" && p.Opcode == opcode.SMSGLoginVerifyWorld) {
		return capturePacket{}, fmt.Errorf("invalid observed capture record %d", f.sequence+1)
	}
	switch p.Direction {
	case "server":
		if !observercapture.LiveServerOpcode(p.Opcode) ||
			(p.Opcode == opcode.SMSGLoginVerifyWorld || p.Opcode == opcode.SMSGNewWorld) &&
				(len(p.Payload) != 20 || !validPose(p.Payload[4:])) {
			return capturePacket{}, fmt.Errorf("invalid observed server record %d", p.Sequence)
		}
	case "client":
		mover, prefix := movementinfo.CanonicalMover(p.Payload)
		if mover != f.character.GUID || prefix == len(p.Payload) || !observercapture.MovementOpcode(uint32(p.Opcode)) {
			return capturePacket{}, fmt.Errorf("invalid observed owner movement record %d", p.Sequence)
		}
	default:
		return capturePacket{}, fmt.Errorf("invalid observed record direction at %d", p.Sequence)
	}
	f.sequence, f.lastUS = p.Sequence, *p.AtUS
	// Present one continuous timeline to the relay and its gait model.
	globalUS := f.offsetUS + *p.AtUS
	globalMS := globalUS / 1000
	p.AtUS, p.AtMS, f.globalUS = &globalUS, &globalMS, globalUS
	return p, nil
}

func followWorldPose(body []byte) ViewPose {
	return ViewPose{MapID: binary.LittleEndian.Uint32(body),
		X: math.Float32frombits(binary.LittleEndian.Uint32(body[4:])), Y: math.Float32frombits(binary.LittleEndian.Uint32(body[8:])),
		Z: math.Float32frombits(binary.LittleEndian.Uint32(body[12:])), Orientation: math.Float32frombits(binary.LittleEndian.Uint32(body[16:]))}
}

func (f *followCapture) characterGUID() uint64 { return f.character.GUID }

func (f *followCapture) characterList() []byte { return liveCharacterList(f.character, f.pose) }

func (f *followCapture) send(ctx context.Context, world *worldWire) (retErr error) {
	if !f.claimed.CompareAndSwap(false, true) {
		return errors.New("this packet-follow session has already been consumed")
	}
	defer func() { _ = f.close() }()
	defer func() {
		if errors.Is(retErr, context.Canceled) {
			if cause := followCancellationCause(ctx); cause != nil {
				retErr = cause
			}
		}
		retErr = followSocketWriteError(ctx, retErr)
		if f.onEnd != nil {
			f.onEnd(retErr)
		}
	}()
	if f.party != nil {
		ready := make(chan struct{})
		partyCtx, stopParty := context.WithCancelCause(ctx)
		ctx = partyCtx
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			select {
			case <-ctx.Done():
				return
			case <-ready:
			}
			done := make(chan struct{})
			if f.party.eventFeed {
				go func() {
					defer close(done)
					if err := f.party.sendEventFeed(ctx, world, f.party.partyChat); err != nil && ctx.Err() == nil {
						stopParty(err)
					}
				}()
			} else {
				close(done)
			}
			if f.party.partyChat {
				if err := f.party.sendFollowParty(ctx, world); err != nil {
					stopParty(err)
				}
			}
			<-done
		}()
		defer func() {
			stopParty(nil)
			<-stopped
		}()
		return f.stream(ctx, world, ready)
	}
	return f.stream(ctx, world, nil)
}

func serveFollowCapture(ctx context.Context, feed *followCapture, realmName, listenIP string, authPort, worldPort int, trace, keepOpen bool) error {
	viewCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	terminal := make(chan error, 1)
	feed.onEnd = func(err error) {
		terminal <- err
		cancel()
	}
	if err := serveObserver(viewCtx, feed, realmName, listenIP, authPort, worldPort, trace, keepOpen, -1); err != nil {
		return err
	}
	select {
	case err := <-terminal:
		if errors.Is(err, errObservedEnded) || errors.Is(err, errObservedViewerDisconnected) {
			log.Print(err)
			return nil
		}
		if ctx.Err() == nil && !errors.Is(err, context.Canceled) && !errors.Is(err, net.ErrClosed) {
			return err
		}
	default:
	}
	if ctx.Err() != nil {
		log.Print("observed relay stopped")
	}
	return nil
}

// Cancellation closes the viewer socket to interrupt a blocked write. Only
// that closure class may yield to the already-signaled stream cause; source
// terminals and independent write errors keep their original disposition.
type followParentContextKey struct{}

func followCancellationCause(ctx context.Context) error {
	cause := context.Cause(ctx)
	// Keep a separately established malformed-viewer/party failure. Only
	// cancellation or socket closure can defer to the original parent.
	if cause != nil && !errors.Is(cause, context.Canceled) && !errors.Is(cause, io.ErrClosedPipe) && !errors.Is(cause, net.ErrClosed) {
		return cause
	}
	// Closing the socket can run before WithCancelCause propagates a parent's
	// cancellation to its child. Consult the original already-canceled context
	// instead of letting that closure become the child's terminal cause.
	if parent, ok := ctx.Value(followParentContextKey{}).(context.Context); ok && parent.Err() != nil {
		return context.Cause(parent)
	}
	return cause
}

func followSocketWriteError(ctx context.Context, err error) error {
	if errors.Is(err, io.ErrClosedPipe) || errors.Is(err, net.ErrClosed) {
		if cause := followCancellationCause(ctx); cause != nil {
			return cause
		}
	}
	return err
}

// A late attachment can have hours of ordinary packets already due. Let
// the stock viewer drain small batches, without changing the presentation
// clock, skipping a row or holding the wire lock between packets.
const (
	followCatchupLag            = 2 * time.Second
	followCatchupBurst          = 8 * time.Millisecond
	followCatchupRowsPerSecond  = 4000
	followCatchupBytesPerSecond = 2 << 20
)

type followPacer struct{ next time.Time }

func (p *followPacer) wait(ctx context.Context, due time.Time, size int, world *worldWire) error {
	now := time.Now()
	late := now.Sub(due) >= followCatchupLag
	world.catchingUp.Store(late)
	if !late {
		p.next = time.Time{}
		return waitUntil(ctx, due)
	}
	// Charge each record against both limits. Time spent decoding, writing
	// or waiting on a worldport already counts. Never bank unused capacity.
	if p.next.Sub(now) >= followCatchupBurst {
		if err := waitUntil(ctx, p.next); err != nil {
			return err
		}
		now = time.Now()
	}
	if p.next.Before(now) {
		p.next = now
	}
	p.next = p.next.Add(max(time.Second/followCatchupRowsPerSecond, time.Duration(size)*time.Second/followCatchupBytesPerSecond))
	return ctx.Err()
}

func (f *followCapture) stream(ctx context.Context, world *worldWire, partyReady chan struct{}) error {
	// The child may be cancelled by the viewer or its party feed while a
	// write is blocked. Interrupt that write without waiting for its deadline.
	stopClose := context.AfterFunc(ctx, func() { _ = world.Close() })
	defer stopClose()
	defer world.catchingUp.Store(false)
	var pacer followPacer
	world.namesMu.Lock()
	world.liveNames = map[uint64]ViewCharacter{f.character.GUID: f.character}
	world.namesMu.Unlock()
	gait := followGroundGait{character: f.character}
	playout := f.startedAt.Add(followPlayoutDelay)
	log.Printf("Viewer attached observed packets to %s", f.character.Name)
	for i := 0; ; i++ {
		var packet capturePacket
		if i < len(f.bootstrap) {
			packet = f.bootstrap[i]
		} else {
			var err error
			packet, err = f.next(ctx)
			if err != nil {
				return err
			}
		}
		elapsed := time.Duration(*packet.AtUS) * time.Microsecond
		due := playout.Add(elapsed)
		if err := pacer.wait(ctx, due, len(packet.Payload), world); err != nil {
			return err
		}
		if packet.Direction == "client" {
			op, body := gait.relay(packet.Opcode, packet.Payload, elapsed, time.Since(due))
			if body == nil {
				continue
			}
			if op == opcode.MSGMoveTeleportAck {
				if err := world.writeThenDisableLocalInput(op, body, f.character.GUID); err != nil {
					return followSocketWriteError(ctx, err)
				}
			} else {
				if err := world.write(op, body); err != nil {
					return followSocketWriteError(ctx, err)
				}
			}
			continue
		}
		if stop := gait.stopBeforeAuthority(packet); stop != nil {
			if err := world.writeThenDisableLocalInput(opcode.MSGMoveTeleportAck, stop, f.character.GUID); err != nil {
				return followSocketWriteError(ctx, err)
			}
		}
		if mover := controlOffAfter(packet, f.character.GUID); mover != 0 {
			if err := world.writeThenDisableLocalInput(packet.Opcode, packet.Payload, mover); err != nil {
				return followSocketWriteError(ctx, err)
			}
		} else if err := world.writeCapturedFrame(ctx, packet.Opcode, packet.Payload); err != nil {
			return followSocketWriteError(ctx, err)
		}
		if gait.observeServer(packet, time.Since(playout)) {
			if err := world.write(opcode.SMSGClientControlUpdate, append(packedGUID(f.character.GUID), 0)); err != nil {
				return followSocketWriteError(ctx, err)
			}
			if partyReady != nil {
				close(partyReady)
				partyReady = nil
			}
		}
	}
}
