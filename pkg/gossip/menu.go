// Package gossip decodes the public Wrath SMSG_GOSSIP_MESSAGE wire format.
// See PlayerMenu::SendGossipMenu in AzerothCore's GossipDef.cpp.
package gossip

import (
	"bytes"
	"encoding/binary"
	"errors"
	"strings"
	"unicode/utf8"
)

type Option struct {
	ID, Icon, BoxMoney uint32
	Coded              bool
	Text, BoxText      string
}

type Menu struct {
	GUID            uint64
	ID, TitleTextID uint32
	Options         []Option
	Quests          []Quest
}

type Quest struct {
	ID, Icon, Flags uint32
	Level           int32
	Repeatable      bool
	Title           string
}

var errMenu = errors.New("malformed gossip menu")

// Text limits are in wire bytes. Preserve ordinary UTF-8 and UI formatting.
func ValidText(s string, limit int) bool {
	return len(s) <= limit && utf8.ValidString(s) && strings.IndexFunc(s, func(c rune) bool {
		return c < 32 && c != '\n' && c != '\r' && c != '\t' || c == 127
	}) < 0
}

type cursor struct {
	rest []byte
	bad  bool
}

func (c *cursor) take(n int) []byte {
	if c.bad || len(c.rest) < n {
		c.bad = true
		return nil
	}
	v := c.rest[:n]
	c.rest = c.rest[n:]
	return v
}
func (c *cursor) word() uint32 {
	if v := c.take(4); v != nil {
		return binary.LittleEndian.Uint32(v)
	}
	return 0
}
func (c *cursor) byte() byte {
	if v := c.take(1); v != nil {
		return v[0]
	}
	return 0
}
func (c *cursor) text(limit int) string {
	n := bytes.IndexByte(c.rest[:min(len(c.rest), limit+1)], 0)
	if c.bad || n < 0 {
		c.bad = true
		return ""
	}
	s := string(c.take(n + 1)[:n])
	if !ValidText(s, limit) {
		c.bad = true
	}
	return s
}

func Decode(p []byte) (*Menu, error) {
	if len(p) < 24 || len(p) > 65536 {
		return nil, errMenu
	}
	c := cursor{rest: p[8:]}
	m := &Menu{GUID: binary.LittleEndian.Uint64(p), ID: c.word(), TitleTextID: c.word()}
	n := c.word()
	if m.GUID == 0 || n > 32 {
		return nil, errMenu
	}
	seen := make(map[uint32]bool, n)
	for range n {
		id, icon, coded := c.word(), c.byte(), c.byte()
		o := Option{ID: id, Icon: uint32(icon), Coded: coded != 0, BoxMoney: c.word(), Text: c.text(4096), BoxText: c.text(4096)}
		if c.bad || coded > 1 || seen[id] {
			return nil, errMenu
		}
		seen[id] = true
		m.Options = append(m.Options, o)
	}
	n = c.word()
	if c.bad || n > 32 {
		return nil, errMenu
	}
	clear(seen)
	for range n {
		q := Quest{ID: c.word(), Icon: c.word(), Level: int32(c.word()), Flags: c.word()}
		repeat := c.byte()
		q.Repeatable = repeat == 1
		q.Title = c.text(512)
		if c.bad || repeat > 1 || q.ID == 0 || q.Title == "" || seen[q.ID] {
			return nil, errMenu
		}
		seen[q.ID] = true
		m.Quests = append(m.Quests, q)
	}
	if c.bad || len(c.rest) != 0 {
		return nil, errMenu
	}
	return m, nil
}
