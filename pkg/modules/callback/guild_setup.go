package modcb

import (
	"context"
	"crypto/sha256"

	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/metadata"
)

// GuildSetupReads binds an explicit guild change to the actual physical
// replies the module decoded. The rank write contains no guild ID, and the
// purchase contains no wallet, guild or prior tab count. Core compares the
// supplied digest after draining its socket; it retains only digests.
type GuildSetupReads struct {
	parts   [5][sha256.Size]byte
	present uint8
}

func GuildSetupMutation(op uint32) bool {
	return op == opcode.CMSGGuildRank || op == opcode.CMSGGuildBankBuyTab
}

func GuildSetupChanged(op uint32, p []byte) bool {
	switch op {
	case opcode.SMSGTransferPending, opcode.SMSGNewWorld, opcode.SMSGLoginVerifyWorld:
		return true
	case opcode.SMSGGuildEvent:
		if len(p) == 0 {
			return true
		}
		switch p[0] {
		case 2, 9, 12, 13, 14, 17, 18, 19: // MOTD, tabard, presence, content or text.
			return false
		}
		return true
	}
	return false
}

func (s *GuildSetupReads) Observe(op uint32, p []byte) {
	var part int
	switch op {
	case opcode.SMSGGuildInfo:
		part = 0
	case opcode.SMSGGuildQueryResponse:
		part = 1
	case opcode.SMSGGuildRoster:
		part = 2
	case opcode.MSGGuildPermissions:
		part = 3
	case opcode.SMSGGuildBankList:
		part = 4
	default:
		if GuildSetupChanged(op, p) {
			s.present = 0
		}
		return
	}
	s.parts[part] = sha256.Sum256(p)
	s.present |= 1 << part
}

func (s *GuildSetupReads) Digest(vault bool) ([sha256.Size]byte, bool) {
	n := 4
	if vault {
		n++
	}
	mask := uint8(1<<n) - 1
	if s.present&mask != mask {
		return [sha256.Size]byte{}, false
	}
	var joined [5 * sha256.Size]byte
	for i := range n {
		copy(joined[i*sha256.Size:], s.parts[i][:])
	}
	return sha256.Sum256(joined[:n*sha256.Size]), true
}

const guildSourceKey = "agentwow-guild-setup-bin"

func WithGuildSetup(ctx context.Context, digest [sha256.Size]byte) context.Context {
	return metadata.AppendToOutgoingContext(ctx, guildSourceKey, string(digest[:]))
}

func IncomingGuildSetup(ctx context.Context) ([sha256.Size]byte, bool) {
	vals := metadata.ValueFromIncomingContext(ctx, guildSourceKey)
	var digest [sha256.Size]byte
	if len(vals) != 1 || len(vals[0]) != len(digest) {
		return digest, false
	}
	copy(digest[:], vals[0])
	return digest, true
}
