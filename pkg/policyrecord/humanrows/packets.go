package humanrows

import (
	"encoding/binary"

	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func packedGUID(b []byte) (uint64, int, bool) {
	if len(b) == 0 {
		return 0, 0, false
	}
	mask, n := b[0], 1
	var guid uint64
	for i := uint(0); i < 8; i++ {
		if mask&(1<<i) != 0 {
			if n >= len(b) {
				return 0, 0, false
			}
			guid |= uint64(b[n]) << (8 * i)
			n++
		}
	}
	return guid, n, true
}

// castHeader is the common prefix of SMSG_SPELL_START and SMSG_SPELL_GO.
type castHeader struct {
	caster    uint64
	castCount uint8
	spell     uint32
	flags     uint32
	timer     uint32 // START: cast time in ms; GO: server clock
}

// castFlagPending marks a cast the server triggered itself (a proc or a
// periodic tick), which no button press produced.
const castFlagPending = 0x1

func decodeCastHeader(b []byte) (castHeader, bool) {
	_, n, ok := packedGUID(b)
	if !ok {
		return castHeader{}, false
	}
	caster, m, ok := packedGUID(b[n:])
	n += m
	if !ok || len(b) < n+13 || caster == 0 {
		return castHeader{}, false
	}
	return castHeader{caster: caster, castCount: b[n], spell: binary.LittleEndian.Uint32(b[n+1:]),
		flags: binary.LittleEndian.Uint32(b[n+5:]), timer: binary.LittleEndian.Uint32(b[n+9:])}, true
}

// SMSG_ATTACKSTART carries two full GUIDs; SMSG_ATTACKSTOP two packed ones.
func decodeAttack(op uint32, b []byte) (attacker, victim uint64, ok bool) {
	if op == opcode.SMSGAttackstart {
		if len(b) < 16 {
			return 0, 0, false
		}
		return binary.LittleEndian.Uint64(b), binary.LittleEndian.Uint64(b[8:]), true
	}
	attacker, n, ok := packedGUID(b)
	if !ok {
		return 0, 0, false
	}
	victim, _, ok = packedGUID(b[n:])
	return attacker, victim, ok
}

// decodeName reads SMSG_NAME_QUERY_RESPONSE: packed GUID, unknown flag,
// name, realm name, race, gender, class.
func decodeName(b []byte) (guid uint64, name string, class uint8, ok bool) {
	guid, n, ok := packedGUID(b)
	if !ok || n >= len(b) || b[n] != 0 {
		return 0, "", 0, false
	}
	n++
	end := n
	for end < len(b) && b[end] != 0 {
		end++
	}
	if end >= len(b) {
		return 0, "", 0, false
	}
	name = string(b[n:end])
	n = end + 1
	for n < len(b) && b[n] != 0 {
		n++
	}
	if n+3 < len(b) {
		class = b[n+3]
	}
	return guid, name, class, true
}

// A player GUID has no high-type bits; creatures, pets and objects do.
func playerGUID(guid uint64) bool { return guid != 0 && guid>>48 == 0 }
