package main

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"io"
	"math/bits"
	"time"

	"github.com/agent-wow/agent-wow/pkg/movementflags"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/worldconn"
)

func (c *capture) send(ctx context.Context, world *worldWire) error {
	if c.Selection != nil {
		return c.sendSynthetic(ctx, world)
	}
	started := time.Now()
	firstMS := *c.Packets[0].AtMS
	self := packedGUID(c.GUID)
	var moveOrder uint32
	deferMovement := true
	for i, record := range c.Packets {
		elapsed := time.Duration(*record.AtMS-firstMS) * time.Millisecond
		if err := waitUntil(ctx, started.Add(elapsed)); err != nil {
			return err
		}
		if record.Direction == "client" {
			if !deferMovement {
				pose := viewerMovement(self, record.Payload, moveOrder, uint32(elapsed.Milliseconds()))
				if pose != nil {
					if err := world.write(opcode.MSGMoveTeleportAck, pose); err != nil {
						return err
					}
					moveOrder++
				}
			}
			continue
		}
		if err := world.writeCapturedFrame(ctx, record.Opcode, record.Payload); err != nil {
			return err
		}
		if record.Opcode == opcode.SMSGNewWorld && i+1 < len(c.Packets) {
			next := time.Duration(*c.Packets[i+1].AtMS-firstMS) * time.Millisecond
			started = resumeCaptureClock(started, next)
		}
		switch record.Opcode {
		case opcode.SMSGTransferPending, opcode.SMSGNewWorld:
			deferMovement = true
		case opcode.SMSGUpdateObject, opcode.SMSGCompressedUpdateObject:
			if deferMovement && leadingSelfCreate(self, record.Opcode, record.Payload) {
				// Root the mirrored player locally so the stock client retains
				// its camera controls while the replay owns the player's position.
				root := binary.LittleEndian.AppendUint32(append([]byte(nil), self...), moveOrder)
				if err := world.write(opcode.SMSGForceMoveRoot, root); err != nil {
					return err
				}
				moveOrder++
				if err := world.write(opcode.SMSGTimeSyncReq, make([]byte, 4)); err != nil {
					return err
				}
				deferMovement = false
			}
		}
	}
	return nil
}

func (c *capture) sendSynthetic(ctx context.Context, world *worldWire) error {
	started := time.Now()
	firstUS := *c.Packets[0].AtUS
	for i, record := range c.Packets {
		elapsed := time.Duration(*record.AtUS-firstUS) * time.Microsecond
		if err := waitUntil(ctx, started.Add(elapsed)); err != nil {
			return err
		}
		if err := world.writeCapturedFrame(ctx, record.Opcode, record.Payload); err != nil {
			return err
		}
		if record.Opcode == opcode.SMSGNewWorld && i+1 < len(c.Packets) {
			next := time.Duration(*c.Packets[i+1].AtUS-firstUS) * time.Microsecond
			started = resumeCaptureClock(started, next)
		}
	}
	return nil
}

func (world *worldWire) writeCapturedFrame(ctx context.Context, op uint16, body []byte) error {
	if op == opcode.SMSGNewWorld {
		select {
		case <-world.teleportAck:
		default:
		}
	}
	var blocks []movementinfo.ObjectBlock
	if world.followNames != nil && (op == opcode.SMSGUpdateObject || op == opcode.SMSGCompressedUpdateObject) {
		blocks = world.beforeFollowPlayers(op, body)
	}
	if err := world.write(op, body); err != nil {
		return err
	}
	if world.followNames != nil && op == opcode.SMSGNameQueryResponse {
		world.rememberFollowName(body)
	} else {
		world.recorded.remember(op, body)
	}
	if world.followNames != nil {
		var ready []uint64
		switch op {
		case opcode.SMSGGroupList, opcode.SMSGGroupDestroyed:
			ready = world.observeFollowRoster(op, body)
		case opcode.SMSGUpdateObject, opcode.SMSGCompressedUpdateObject:
			ready = world.afterFollowPlayers(blocks)
		}
		for _, guid := range ready {
			if err := world.followNameQuery(binary.LittleEndian.AppendUint64(nil, guid)); err != nil {
				return err
			}
		}
	}
	if op == opcode.SMSGNewWorld {
		return world.waitForWorldport(ctx)
	}
	return nil
}

// Preserve the original spacing of the frames after a slower local map load.
func resumeCaptureClock(started time.Time, next time.Duration) time.Time {
	if late := time.Since(started.Add(next)); late > 0 {
		return started.Add(late)
	}
	return started
}

// In AzerothCore's ordinary ground login, the initial self update leads the
// update packet. A login already on a transport can put that transport first.
// This prototype leaves control and relocation alone until it sees a leading
// self create. It does not scan arbitrary variable-length object blocks.
func leadingSelfCreate(self []byte, op uint16, body []byte) bool {
	const prefixSize = 4 + 1
	needed := prefixSize + len(self) + 1 + 2
	if op == opcode.SMSGCompressedUpdateObject {
		if len(body) < 4 {
			return false
		}
		size := binary.LittleEndian.Uint32(body)
		if size < uint32(needed) || size > worldconn.MaxPacketSize {
			return false
		}
		zipped, err := zlib.NewReader(bytes.NewReader(body[4:]))
		if err != nil {
			return false
		}
		defer zipped.Close()
		body = make([]byte, needed)
		if _, err := io.ReadFull(zipped, body); err != nil {
			return false
		}
	}
	if len(body) < needed || binary.LittleEndian.Uint32(body) == 0 || (body[4] != 2 && body[4] != 3) {
		return false
	}
	objectType := prefixSize + len(self)
	return bytes.Equal(body[prefixSize:objectType], self) && body[objectType] == 4 &&
		binary.LittleEndian.Uint16(body[objectType+1:])&1 != 0
}

func waitUntil(ctx context.Context, when time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	delay := time.Until(when)
	if delay <= 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func packedGUID(guid uint64) []byte {
	result := []byte{0}
	for i := range 8 {
		b := byte(guid >> (8 * i))
		if b != 0 {
			result[0] |= 1 << i
			result = append(result, b)
		}
	}
	return result
}

// Agent movement packets begin with a packed GUID and MovementInfo. This first
// replay maps ground poses to ordinary same-map teleports for the local player.
// Keeping its flags stationary prevents the local client from inventing motion
// between poses. This is stepped movement until an observer actor can be used.
func viewerMovement(self, body []byte, order, viewerTime uint32) []byte {
	if len(body) == 0 {
		return nil
	}
	guidLength := 1 + bits.OnesCount8(body[0])
	if len(body) != guidLength+30 || !bytes.Equal(body[:guidLength], self) {
		return nil
	}
	info := body[guidLength:]
	if !movementflags.GroundCompatible(binary.LittleEndian.Uint32(info), uint32(binary.LittleEndian.Uint16(info[4:]))) ||
		!validPose(info[10:26]) {
		return nil
	}
	result := binary.LittleEndian.AppendUint32(append([]byte(nil), self...), order)
	stationary := make([]byte, 30)
	binary.LittleEndian.PutUint32(stationary, 0x800) // MOVEMENTFLAG_ROOT
	binary.LittleEndian.PutUint32(stationary[6:], viewerTime)
	copy(stationary[10:26], info[10:26])
	return append(result, stationary...)
}
