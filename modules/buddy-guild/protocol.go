package buddyguild

import (
	"bytes"
	"encoding/binary"
	"errors"
	"sort"
	"unicode/utf8"

	guildv1 "github.com/agent-wow/agent-wow/modules/buddy-guild/api"
)

// Build 12340 GuildPackets.cpp writes six tab records for every rank, including
// unpurchased tabs. Each rank's configured quota comes from the roster. The
// permission reply instead contains this particular member's remaining quota.
const (
	tabCount      = 6
	rankCount     = 10
	depositRights = 3 // GUILD_BANK_RIGHT_VIEW_TAB | GUILD_BANK_RIGHT_PUT_ITEM
)

var errPacket = errors.New("malformed or incomplete guild observation")

type reader struct {
	data []byte
	bad  bool
}

func (r *reader) take(n int) []byte {
	if n < 0 || len(r.data) < n || r.bad {
		r.bad = true
		return nil
	}
	p := r.data[:n]
	r.data = r.data[n:]
	return p
}
func (r *reader) byte() uint8 {
	p := r.take(1)
	if p == nil {
		return 0
	}
	return p[0]
}
func (r *reader) word() uint32 {
	p := r.take(4)
	if p == nil {
		return 0
	}
	return binary.LittleEndian.Uint32(p)
}
func (r *reader) guid() uint64 {
	p := r.take(8)
	if p == nil {
		return 0
	}
	return binary.LittleEndian.Uint64(p)
}
func (r *reader) text(limit int) string {
	if r.bad {
		return ""
	}
	n := bytes.IndexByte(r.data[:min(len(r.data), limit+1)], 0)
	if n < 0 || !utf8.Valid(r.data[:n]) {
		r.bad = true
		return ""
	}
	return string(r.take(n + 1)[:n])
}
func (r *reader) done() error {
	if r.bad || len(r.data) != 0 {
		return errPacket
	}
	return nil
}

func guildInfo(body []byte) (string, error) {
	r := reader{data: body}
	name := r.text(128)
	r.take(12)
	if name == "" {
		return "", errPacket
	}
	return name, r.done()
}

func guildNames(body []byte, id uint32) (string, []string, error) {
	r := reader{data: body}
	if r.word() != id {
		return "", nil, errPacket
	}
	name := r.text(128)
	names := make([]string, rankCount)
	for i := range names {
		names[i] = r.text(128)
	}
	r.take(20) // Public emblem and colors.
	count := r.word()
	if name == "" || count == 0 || count > rankCount || r.done() != nil {
		return "", nil, errPacket
	}
	for _, rank := range names[:count] {
		if rank == "" {
			return "", nil, errPacket
		}
	}
	return name, names[:count], nil
}

func guildRoster(body []byte, names []string, self uint64) ([]*guildv1.Rank, []*guildv1.Member, uint32, error) {
	r := reader{data: body}
	n := r.word()
	r.text(4096) // MOTD and info are not needed for bank access.
	r.text(4096)
	count := r.word()
	if count == 0 || int(count) != len(names) || count > rankCount {
		return nil, nil, 0, errPacket
	}
	ranks := make([]*guildv1.Rank, count)
	for i := range ranks {
		rank := &guildv1.Rank{Index: uint32(i), Name: names[i], GuildFlags: r.word(), MoneyWithdrawalLimit: r.word()}
		for range tabCount {
			rank.Tabs = append(rank.Tabs, &guildv1.TabRights{Flags: r.word(), WithdrawalStacksPerDay: r.word()})
		}
		ranks[i] = rank
	}
	if n == 0 || uint64(n) > uint64(len(r.data)/23) {
		return nil, nil, 0, errPacket
	}
	members := make([]*guildv1.Member, 0, n)
	seen := make(map[uint64]bool, n)
	var ownRank uint32
	for range n {
		id, online := r.guid(), r.byte()
		name := r.text(128)
		rank := r.word()
		r.take(7) // Level, class, gender and zone.
		if online == 0 {
			r.take(4)
		}
		r.text(4096)
		r.text(4096)
		if r.bad || id == 0 || id>>48 != 0 || seen[id] || name == "" || rank >= count {
			return nil, nil, 0, errPacket
		}
		seen[id] = true
		members = append(members, &guildv1.Member{Guid: id, RankIndex: rank})
		if id == self {
			ownRank = rank
		}
	}
	if !seen[self] || r.done() != nil {
		return nil, nil, 0, errPacket
	}
	sort.Slice(members, func(i, j int) bool { return members[i].Guid < members[j].Guid })
	return ranks, members, ownRank, nil
}

func permissions(body []byte, own *guildv1.Rank) (uint32, error) {
	r := reader{data: body}
	if r.word() != own.Index || r.word() != own.GuildFlags || r.word() != own.MoneyWithdrawalLimit {
		return 0, errPacket
	}
	n := r.byte()
	if n > tabCount {
		return 0, errPacket
	}
	for _, t := range own.Tabs {
		if r.word() != t.Flags {
			return 0, errPacket
		}
		r.word() // Remaining withdrawals are not the rank's configured quota.
	}
	return uint32(n), r.done()
}

// Consume the complete full tab-zero response, including actual item records.
// The response reports bank state without echoing a banker GUID or a price.
func fullBankTabCount(body []byte) (uint32, error) {
	r := reader{data: body}
	r.guid() // Guild-bank balance, never the purchaser's own wallet.
	if r.byte() != 0 {
		return 0, errPacket
	}
	r.word()
	if r.byte() != 1 {
		return 0, errPacket
	}
	tabs := r.byte()
	if tabs > tabCount {
		return 0, errPacket
	}
	for range tabs {
		r.text(256)
		r.text(4096)
	}
	items := r.byte()
	var seen [98]bool
	if int(items) > len(seen) {
		return 0, errPacket
	}
	for range items {
		slot := r.byte()
		if int(slot) >= len(seen) || seen[slot] {
			return 0, errPacket
		}
		seen[slot] = true
		if r.word() == 0 {
			continue
		}
		r.word()
		if r.word() != 0 {
			r.word()
		}
		r.take(9) // Stack, permanent enchant and charges.
		sockets := r.byte()
		if sockets > 3 {
			return 0, errPacket
		}
		r.take(int(sockets) * 5)
	}
	return uint32(tabs), r.done()
}

func encodeRank(rank *guildv1.Rank) []byte {
	b := binary.LittleEndian.AppendUint32(nil, rank.Index)
	b = binary.LittleEndian.AppendUint32(b, rank.GuildFlags)
	b = append(b, rank.Name...)
	b = append(b, 0)
	b = binary.LittleEndian.AppendUint32(b, rank.MoneyWithdrawalLimit)
	for _, t := range rank.Tabs {
		b = binary.LittleEndian.AppendUint32(b, t.Flags)
		b = binary.LittleEndian.AppendUint32(b, t.WithdrawalStacksPerDay)
	}
	return b
}
