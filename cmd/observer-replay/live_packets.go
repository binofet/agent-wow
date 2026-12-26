package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"sync/atomic"
	"time"

	"github.com/agent-wow/agent-wow/pkg/maps"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// An observation input can carry the game server's own packets for the watched
// character. The client then draws what the server sent. The ordinary samples
// go on beside them: they prove the source is alive and supply what no packet
// after login repeats, such as names, the spellbook, the bars and the group.

const (
	packetsMethod      = "buddy-world.packets"
	packetPollInterval = 50 * time.Millisecond
)

var errPacketFeed = errors.New("live buddy feed stopped: invalid packet feed")

type livePacketRow struct {
	Number uint64 `json:"n"`
	// AtMS is the arrival on the source's clock. Zero belongs to the starting
	// picture, which has no pace of its own.
	AtMS    uint64 `json:"atMs"`
	Client  bool   `json:"client"` // Sent by the watched character: its own movement.
	Opcode  uint16 `json:"opcode"`
	Payload []byte `json:"payload"`
}

type livePacketReply struct {
	NowMS uint64          `json:"nowMs"`
	More  bool            `json:"more"` // The starting picture continues in the next reply.
	Rows  []livePacketRow `json:"rows"`
}

// The local server owns login, map entry and the session. A source can never
// supply these, whatever its own filter lets through.
func livePacketAllowed(op uint16) bool {
	switch op {
	case opcode.SMSGAuthChallenge, opcode.SMSGAuthResponse, opcode.SMSGAuthSRP6Response, opcode.SMSGWardenData,
		opcode.SMSGRedirectClient, opcode.SMSGAddonInfo, opcode.SMSGClientcacheVersion, opcode.SMSGCharEnum,
		opcode.SMSGUpdateAccountData, opcode.SMSGAccountDataTimes, opcode.SMSGPong, opcode.SMSGTimeSyncReq,
		opcode.SMSGLogoutResponse, opcode.SMSGLogoutComplete, opcode.SMSGLogoutCancelAck,
		opcode.SMSGTriggerCinematic, opcode.SMSGTriggerMovie,
		opcode.SMSGLoginVerifyWorld, opcode.SMSGTransferPending, opcode.SMSGNewWorld:
		return false
	default:
		return opcode.WorldName(uint32(op)) != "" && opcode.WorldName(uint32(op)) != "UNKNOWN"
	}
}

type livePacketFeed struct {
	buddy  *liveBuddy
	number uint64
	lastAt uint64
}

func (f *livePacketFeed) read(ctx context.Context, start bool) (livePacketReply, error) {
	var reply livePacketReply
	if err := f.buddy.readWithParams(ctx, packetsMethod, struct {
		Start bool `json:"start"`
	}{start}, &reply); err != nil {
		return reply, fmt.Errorf("live buddy feed stopped: %w", err)
	}
	for _, row := range reply.Rows {
		// A number is never skipped, and time never runs backwards.
		if row.Number != f.number+1 || row.AtMS < f.lastAt || !row.Client && !livePacketAllowed(row.Opcode) {
			return reply, errPacketFeed
		}
		f.number, f.lastAt = row.Number, row.AtMS
	}
	return reply, nil
}

func (b *liveBuddy) sendPackets(ctx context.Context, world *worldWire) error {
	frame, err := b.sample(ctx)
	if err != nil {
		return err
	}
	world.questions.begin(frame.pets)
	if err := world.replacePublicNames(liveFrame{}, frame); err != nil {
		return err
	}
	world.equipment.replace(frame)
	entry := liveWorldPosition(frame.pose)
	if err := world.write(opcode.SMSGLoginVerifyWorld, entry); err != nil {
		return err
	}
	if err := frame.ui.sendBeforeSelf(world); err != nil {
		return err
	}
	began := time.Now()
	gait := followGroundGait{character: frame.actor}
	gait.resetVisit(capturePacket{Opcode: opcode.SMSGLoginVerifyWorld, Payload: entry})
	feed := livePacketFeed{buddy: b}
	created := false
	// Set once the packets say how the character moves. The samples stay out of it then.
	var ownMovement atomic.Bool
	for start, more := true, true; more; start = false {
		reply, err := feed.read(ctx, start)
		if err != nil {
			return err
		}
		for _, row := range reply.Rows {
			if row.AtMS != 0 || row.Client {
				return errPacketFeed
			}
			self, err := world.relayObserved(ctx, &gait, row.packet(), 0, 0)
			if err != nil {
				return err
			}
			created = created || self
			if row.moves(frame.actor.GUID) {
				ownMovement.Store(true)
			}
		}
		more = reply.More
	}
	if !created {
		return errors.New("live buddy feed stopped: the starting picture has no watched character")
	}
	if err := world.write(opcode.SMSGTimeSyncReq, make([]byte, 4)); err != nil {
		return err
	}
	sequence := liveSequence{started: began, splineID: 1 << 24}
	if err := frame.ui.sendGroup(world, nil, &sequence); err != nil {
		return err
	}
	// The starting picture has the field, but not the message to a player who already sits.
	if err := frame.ui.sendStand(world, frame.actor.GUID, nil); err != nil {
		return err
	}
	if err := sendMatchStates(world, nil, frame); err != nil {
		return err
	}
	log.Printf("Viewer attached live to %s in %s", b.character.Name, maps.MapName(frame.pose.MapID))

	// A busy source answers a sample late. The packets must not wait for it.
	ctx, stop := context.WithCancelCause(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		stop(b.sampleBesidePackets(ctx, world, frame, &sequence, &ownMovement))
	}()
	err = feed.play(ctx, world, &gait, began, &ownMovement)
	stop(err)
	<-done
	if errors.Is(err, context.Canceled) {
		return context.Cause(ctx)
	}
	return err
}

func (row livePacketRow) packet() capturePacket {
	direction := "server"
	if row.Client {
		direction = "client"
	}
	return capturePacket{Direction: direction, Opcode: row.Opcode, Payload: row.Payload}
}

// moves reports whether the packet says how the watched character moves: its own
// step, or a path the server sends it along. In flight no step follows until the
// landing, and a sampled hop would put a walk in the place of the path.
func (row livePacketRow) moves(self uint64) bool {
	if row.Client {
		return true
	}
	if row.Opcode != opcode.SMSGMonsterMove && row.Opcode != opcode.SMSGMonsterMoveTransport {
		return false
	}
	mover, _ := movementinfo.CanonicalMover(row.Payload)
	return mover == self
}

// play keeps the original spacing of the packets, one playout delay behind.
func (f *livePacketFeed) play(ctx context.Context, world *worldWire, gait *followGroundGait, began time.Time, ownMovement *atomic.Bool) error {
	for {
		reply, err := f.read(ctx, false)
		if err != nil {
			return err
		}
		received := time.Now()
		for _, row := range reply.Rows {
			age := time.Duration(int64(reply.NowMS)-int64(row.AtMS)) * time.Millisecond
			due := received.Add(followPlayoutDelay - age)
			if err := waitUntil(ctx, due); err != nil {
				return err
			}
			if row.moves(f.buddy.character.GUID) {
				ownMovement.Store(true)
			}
			if _, err := world.relayObserved(ctx, gait, row.packet(), due.Sub(began), time.Since(due)); err != nil {
				return err
			}
		}
		if err := waitUntil(ctx, received.Add(packetPollInterval)); err != nil {
			return err
		}
	}
}

func (b *liveBuddy) sampleBesidePackets(ctx context.Context, world *worldWire, previous liveFrame, sequence *liveSequence, ownMovement *atomic.Bool) error {
	tick := time.NewTicker(snapshotInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
		sampleStart := time.Now()
		next, err := b.sample(ctx)
		if errors.Is(err, errBuddySessionChanged) || ctx.Err() != nil {
			return errors.Join(err, ctx.Err())
		}
		if err != nil {
			return fmt.Errorf("live buddy feed stopped: %w", err)
		}
		if next.pose.MapID != previous.pose.MapID {
			b.endObservation()
			return errors.New("live buddy feed stopped: the watched character changed maps")
		}
		if err := world.replacePublicNames(previous, next); err != nil {
			return err
		}
		world.equipment.replace(next)
		if err := world.questions.retry(world, next.pets); err != nil {
			return err
		}
		if next.pose != previous.pose && !ownMovement.Load() {
			// An older source does not say how the character itself moves.
			at := uint32(time.Since(sequence.started).Milliseconds())
			op, body := livePoseUpdate(next.actor, previous.pose, next.pose, sequence.splineID, sequence.moveOrder, at)
			if body == nil {
				return errMissingPose
			}
			if err := world.write(op, body); err != nil {
				return err
			}
			if op == opcode.SMSGMonsterMove {
				sequence.splineID++
			} else {
				sequence.moveOrder++
			}
		}
		// Buffs, the stance, sitting and standing arrive as packets.
		next.ui.auras, next.ui.form, next.ui.stand = nil, nil, nil
		if err := next.ui.sendChanges(world, next.actor.GUID, liveInterface{
			buttons: previous.ui.buttons, spells: slices.Clone(previous.ui.spells), group: previous.ui.group,
		}, sequence); err != nil {
			return err
		}
		if next.states == nil {
			next.states = previous.states
		}
		if err := sendMatchStates(world, previous.states, next); err != nil {
			return err
		}
		if world.trace {
			log.Printf("Observation verified %d", sampleStart.UnixNano())
		}
		previous = next
	}
}

// relayObserved writes one observed packet and reports whether it created the
// watched character. The viewer's own input stays off throughout.
func (world *worldWire) relayObserved(ctx context.Context, gait *followGroundGait, packet capturePacket, elapsed, late time.Duration) (bool, error) {
	self := gait.character.GUID
	// Movement runs from its delivery, which a slow viewer can hold up.
	playout := time.Now().Add(-elapsed - max(late, 0))
	if packet.Direction == "client" {
		op, body := gait.relay(packet.Opcode, packet.Payload, elapsed, late)
		if body == nil {
			return false, nil
		}
		if op == opcode.MSGMoveTeleportAck {
			return false, world.writeThenDisableLocalInput(op, body, self)
		}
		return false, world.write(op, body)
	}
	if stop := gait.stopBeforeAuthority(packet); stop != nil {
		if err := world.writeThenDisableLocalInput(opcode.MSGMoveTeleportAck, stop, self); err != nil {
			return false, err
		}
	}
	if mover := controlOffAfter(packet, self); mover != 0 {
		if err := world.writeThenDisableLocalInput(packet.Opcode, packet.Payload, mover); err != nil {
			return false, err
		}
	} else if err := world.writeCapturedFrame(ctx, packet.Opcode, packet.Payload); err != nil {
		return false, err
	}
	if !gait.observeServer(packet, time.Since(playout)) {
		return false, nil
	}
	return true, world.write(opcode.SMSGClientControlUpdate, append(packedGUID(self), 0))
}
