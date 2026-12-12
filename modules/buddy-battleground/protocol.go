// Package buddybattleground exposes the battleground queue, status, scoreboard,
// world states and spirit guide packets as observations and plain presses. It
// makes no gameplay decision and refuses no press on gameplay grounds.
package buddybattleground

import (
	"encoding/binary"
	"errors"

	battlegroundv1 "github.com/agent-wow/agent-wow/modules/buddy-battleground/api"
)

// Protocol sources (normal public client/server packets, never database access):
// https://github.com/azerothcore/azerothcore-wotlk/blob/master/src/server/game/Handlers/BattleGroundHandler.cpp
// https://github.com/azerothcore/azerothcore-wotlk/blob/master/src/server/game/Battlegrounds/BattlegroundMgr.cpp (BuildBattlegroundStatusPacket)
// https://github.com/azerothcore/azerothcore-wotlk/blob/master/src/server/game/Battlegrounds/Battleground.cpp (BuildPvPLogDataPacket)
// https://github.com/azerothcore/azerothcore-wotlk/blob/master/src/server/game/Server/Packets/WorldStatePackets.cpp
const (
	maxScoreboardPlayers = 80
	maxObjectives        = 8
	maxWorldStates       = 4096
	// The 3.3.5 client and server exchange this constant in the port packets.
	portMagic = 0x1F90
)

var (
	errMalformed   = errors.New("malformed battleground packet")
	errUnsupported = errors.New("unsupported battleground packet variant")
)

type reader struct {
	data []byte
	err  error
}

func (r *reader) take(n int) []byte {
	if r.err != nil || n < 0 || n > len(r.data) {
		r.err = errMalformed
		return nil
	}
	value := r.data[:n]
	r.data = r.data[n:]
	return value
}
func (r *reader) u8() uint32 {
	if value := r.take(1); value != nil {
		return uint32(value[0])
	}
	return 0
}
func (r *reader) u16() uint32 {
	if value := r.take(2); value != nil {
		return uint32(binary.LittleEndian.Uint16(value))
	}
	return 0
}
func (r *reader) u32() uint32 {
	if value := r.take(4); value != nil {
		return binary.LittleEndian.Uint32(value)
	}
	return 0
}
func (r *reader) u64() uint64 {
	if value := r.take(8); value != nil {
		return binary.LittleEndian.Uint64(value)
	}
	return 0
}
func (r *reader) finish() error {
	if r.err != nil || len(r.data) != 0 {
		return errMalformed
	}
	return nil
}

// SMSG_BATTLEFIELD_STATUS. An empty slot is `u32 slot, u64 0`. Otherwise:
// u32 slot, u8 arenaType, u8 isArena(0x0|0xE), u32 bgTypeId, u16 0x1F90,
// u8 minLevel, u8 maxLevel, u32 clientInstanceId, u8 rated, u32 status, then a
// tail that depends on status.
func decodeStatus(payload []byte) (*battlegroundv1.QueueSlot, error) {
	r := reader{data: payload}
	slot := &battlegroundv1.QueueSlot{QueueSlot: r.u32()}
	if len(r.data) == 8 {
		if r.u64() != 0 {
			return nil, errMalformed
		}
		return slot, r.finish()
	}
	slot.ArenaType = r.u8()
	r.u8()
	slot.BgTypeId = r.u32()
	r.u16()
	slot.MinLevel, slot.MaxLevel = r.u8(), r.u8()
	slot.ClientInstanceId = r.u32()
	slot.Rated = r.u8() != 0
	slot.WireStatus = r.u32()
	switch slot.WireStatus {
	case 1:
		slot.Status = battlegroundv1.SlotStatus_WAIT_QUEUE
		slot.AverageWaitMs, slot.TimeInQueueMs = r.u32(), r.u32()
	case 2:
		slot.Status = battlegroundv1.SlotStatus_WAIT_JOIN
		slot.MapId = r.u32()
		r.u64()
		slot.InviteExpiresMs = r.u32()
	case 3:
		slot.Status = battlegroundv1.SlotStatus_IN_PROGRESS
		slot.MapId = r.u32()
		r.u64()
		slot.AutoLeaveMs, slot.ElapsedMs = r.u32(), r.u32()
		slot.AllianceTeam = r.u8() != 0
	case 4:
		slot.Status = battlegroundv1.SlotStatus_WAIT_LEAVE
	default:
		if r.err == nil {
			return nil, errUnsupported
		}
	}
	return slot, r.finish()
}

// SMSG_GROUP_JOINED_BATTLEGROUND: i32 result, plus u64 for two failure codes.
func decodeJoinResult(payload []byte) (int32, error) {
	r := reader{data: payload}
	result := int32(r.u32())
	if len(r.data) == 8 {
		r.u64()
	}
	return result, r.finish()
}

// MSG_PVP_LOG_DATA (battleground): u8 type(0), u8 ended, [u8 winner],
// u32 count, then per player u64 guid, u32 killingBlows, u32 honorableKills,
// u32 deaths, u32 bonusHonor, u32 damage, u32 healing, u32 n, u32[n].
func decodeScoreboard(payload []byte) (*battlegroundv1.Scoreboard, error) {
	r := reader{data: payload}
	if r.u8() != 0 {
		if r.err != nil {
			return nil, errMalformed
		}
		return nil, errUnsupported // arena layout
	}
	board := &battlegroundv1.Scoreboard{Known: true}
	switch r.u8() {
	case 0:
	case 1:
		board.Ended, board.Winner = true, r.u8()
	default:
		return nil, errMalformed
	}
	count := r.u32()
	if r.err != nil || count > maxScoreboardPlayers {
		return nil, errMalformed
	}
	for i := uint32(0); i < count; i++ {
		p := &battlegroundv1.PlayerScore{Guid: r.u64(), KillingBlows: r.u32(), HonorableKills: r.u32(),
			Deaths: r.u32(), BonusHonor: r.u32(), DamageDone: r.u32(), HealingDone: r.u32()}
		n := r.u32()
		if r.err != nil || n > maxObjectives {
			return nil, errMalformed
		}
		for j := uint32(0); j < n; j++ {
			p.Objectives = append(p.Objectives, r.u32())
		}
		board.Players = append(board.Players, p)
	}
	return board, r.finish()
}

type worldStateInit struct {
	mapID, zoneID, areaID uint32
	values                map[uint32]int32
}

// SMSG_INIT_WORLD_STATES: i32 map, i32 zone, i32 area, u16 count, {i32 id, i32 value}.
func decodeWorldStateInit(payload []byte) (*worldStateInit, error) {
	r := reader{data: payload}
	init := &worldStateInit{mapID: r.u32(), zoneID: r.u32(), areaID: r.u32()}
	count := r.u16()
	if r.err != nil || count > maxWorldStates || len(r.data) != int(count)*8 {
		return nil, errMalformed
	}
	init.values = make(map[uint32]int32, count)
	for i := uint32(0); i < count; i++ {
		id := r.u32()
		init.values[id] = int32(r.u32())
	}
	return init, r.finish()
}

// SMSG_UPDATE_WORLD_STATE: i32 id, i32 value.
func decodeWorldStateUpdate(payload []byte) (uint32, int32, error) {
	r := reader{data: payload}
	id, value := r.u32(), int32(r.u32())
	return id, value, r.finish()
}

// SMSG_AREA_SPIRIT_HEALER_TIME: u64 guide, u32 msUntilNextResurrect.
func decodeSpiritHealerTime(payload []byte) (uint64, uint32, error) {
	r := reader{data: payload}
	guid, ms := r.u64(), r.u32()
	return guid, ms, r.finish()
}

// SMSG_PVP_CREDIT: u32 honor, u64 victim, u32 victimRank.
func decodeHonorCredit(payload []byte) (*battlegroundv1.HonorCredit, error) {
	r := reader{data: payload}
	credit := &battlegroundv1.HonorCredit{Honor: r.u32(), VictimGuid: r.u64(), VictimRank: r.u32()}
	return credit, r.finish()
}

// CMSG_BATTLEMASTER_JOIN: u64 guid, u32 bgTypeId, u32 instanceId, u8 joinAsGroup.
func encodeQueueJoin(guid uint64, bgTypeID, instanceID uint32, asGroup bool) []byte {
	payload := binary.LittleEndian.AppendUint64(make([]byte, 0, 17), guid)
	payload = binary.LittleEndian.AppendUint32(payload, bgTypeID)
	payload = binary.LittleEndian.AppendUint32(payload, instanceID)
	if asGroup {
		return append(payload, 1)
	}
	return append(payload, 0)
}

// CMSG_BATTLEFIELD_PORT: u8 arenaType, u8 0, u32 bgTypeId, u16 0x1F90, u8 action.
func encodePort(arenaType uint8, bgTypeID uint32, enter bool) []byte {
	payload := binary.LittleEndian.AppendUint32([]byte{arenaType, 0}, bgTypeID)
	payload = binary.LittleEndian.AppendUint16(payload, portMagic)
	if enter {
		return append(payload, 1)
	}
	return append(payload, 0)
}

// CMSG_LEAVE_BATTLEFIELD: u8, u8, u32 bgTypeId, u16. The server reads none of it.
func encodeLeave(bgTypeID uint32) []byte {
	payload := binary.LittleEndian.AppendUint32([]byte{0, 0}, bgTypeID)
	return binary.LittleEndian.AppendUint16(payload, portMagic)
}
