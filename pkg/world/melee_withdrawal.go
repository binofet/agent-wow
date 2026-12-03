package world

import (
	"encoding/binary"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// A targetless CMSG_ATTACKSTOP acts on the realm's current victim. Process
// incoming actor identity in socket order, independently of module callbacks.
func (t *transportScopeState) observeMeleeStart(op uint16, body []byte) {
	if t.meleeStart.Revision == 0 {
		return
	}
	var attacker uint64
	switch op {
	case opcode.SMSGAttackstart:
		if len(body) >= 8 {
			attacker = binary.LittleEndian.Uint64(body)
		}
	case opcode.SMSGAttackstop, opcode.SMSGAttackerstateupdate:
		cursor := teleportCursor{body: body}
		if op == opcode.SMSGAttackerstateupdate {
			cursor.take(4)
		}
		attacker = cursor.guid()
		if cursor.bad {
			attacker = 0
		}
	default:
		return
	}
	// A malformed or unidentifiable actor cannot qualify this older attempt.
	// An established foreign attacker never changes the current body's swing.
	if attacker == 0 || attacker == t.scope.GetSelfGuid() {
		t.meleeStart = modsession.MeleeStart{}
	}
}
