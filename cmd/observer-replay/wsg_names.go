package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/agent-wow/agent-wow/internal/observercapture"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// The operator pins the ten controlled original sessions. Never take a name
// from the manifest, the viewer, chat, or a nearby unit of unknown type.
type wsgSource struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

type wsgPlayer struct {
	character ViewCharacter
	started   time.Time
}

type wsgNames struct {
	roster  map[uint64]wsgPlayer
	visible map[uint64]bool
	primed  map[uint64]bool
	inMatch bool
	at      time.Time
}

var errWSGRoster = errors.New("expected a private roster of ten distinct pinned WSG session headers including the watched session")

func wsgFile(path string) (*os.File, error) {
	if !filepath.IsAbs(path) {
		return nil, errWSGRoster
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil || real != path {
		return nil, errWSGRoster
	}
	return openPrivateCapture(path)
}

func (s wsgSource) read() (followHeader, error) {
	var h followHeader
	f, err := wsgFile(s.Path)
	if err != nil {
		return h, errWSGRoster
	}
	defer f.Close()
	line, err := bufio.NewReaderSize(f, 16384).ReadSlice('\n')
	sum := sha256.Sum256(line)
	if err != nil || hex.EncodeToString(sum[:]) != s.SHA256 || decodeCaptureLine(line, &h) != nil ||
		h.Format != observercapture.LiveFormat || h.Source != observercapture.LiveSource || h.StartedAt.IsZero() || h.SessionID == "" || h.Selection == nil || !validCharacterName(h.Character.Name) {
		return h, errWSGRoster
	}
	return h, nil
}

func wsgFaction(race byte) int {
	switch race {
	case 1, 3, 4, 7, 11:
		return 1
	case 2, 5, 6, 8, 10:
		return 2
	}
	return 0
}

func (f *followCapture) loadWSG(path string) error {
	file, err := wsgFile(path)
	if err != nil {
		return errWSGRoster
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, 65537))
	var sources []wsgSource
	if err != nil || len(raw) > 65536 || decodeCaptureLine(raw, &sources) != nil || len(sources) != 10 {
		return errWSGRoster
	}
	roster := make(map[uint64]wsgPlayer)
	sessions, names := map[string]bool{}, map[string]bool{}
	self := false
	alliance := 0
	for _, src := range sources {
		h, err := src.read()
		if err != nil {
			return err
		}
		c := capture{GUID: h.Character.GUID, Name: h.Character.Name, Selection: h.Selection}
		player, _ := c.selectionCharacter()
		if !validViewerCharacter(player) || player.Class > 11 || player.Class == 10 || names[strings.ToLower(c.Name)] || sessions[h.SessionID] || roster[c.GUID].character.GUID != 0 {
			return errWSGRoster
		}
		switch wsgFaction(player.Race) {
		case 1:
			alliance++
		case 0:
			return errWSGRoster
		}
		if c.GUID == f.character.GUID {
			self = src.Path == f.path && f.character == player && h.SessionID == f.session && h.StartedAt.Equal(f.startedAt)
		}
		roster[c.GUID] = wsgPlayer{player, h.StartedAt}
		sessions[h.SessionID], names[strings.ToLower(c.Name)] = true, true
	}
	if !self || alliance != 5 {
		return errWSGRoster
	}
	f.wsg = &wsgNames{roster: roster, visible: make(map[uint64]bool), primed: make(map[uint64]bool)}
	return nil
}

// Only the observed world can establish visibility. Process departures
// before sending the packet to prevent a concurrent query using old proof.
func (world *worldWire) wsgPacket(p capturePacket, at time.Time) {
	world.namesMu.Lock()
	defer world.namesMu.Unlock()
	n := world.followNames
	w := n.wsg
	w.at = at
	switch p.Opcode {
	case opcode.SMSGTransferPending, opcode.SMSGNewWorld, opcode.SMSGLoginVerifyWorld:
		clear(w.visible)
		clear(w.primed)
		clear(n.pending)
		w.inMatch = p.Opcode != opcode.SMSGTransferPending && len(p.Payload) == 20 && binary.LittleEndian.Uint32(p.Payload) == 489
	case opcode.SMSGDestroyObject:
		id, _ := movementinfo.HullPacketSubject(uint32(p.Opcode), p.Payload)
		if id == 0 {
			clear(w.visible)
		} else {
			delete(w.visible, id)
			delete(n.pending, id)
		}
	}
}

func (w *wsgNames) player(guid uint64) (ViewCharacter, bool) {
	if w == nil || !w.inMatch || !w.visible[guid] {
		return ViewCharacter{}, false
	}
	return w.roster[guid].character, true
}

func (w *wsgNames) observe(block movementinfo.ObjectBlock, fields uint32) {
	if !w.inMatch {
		return
	}
	p, ok := w.roster[block.GUID]
	if !ok {
		return
	}
	c := p.character
	w.visible[block.GUID] = block.ObjectType == 4 && !w.at.Before(p.started) && byte(fields) == c.Race && byte(fields>>8) == c.Class && byte(fields>>16) == c.Gender
}

func (names *followRosterNames) withdrawWSG(block movementinfo.ObjectBlock) {
	switch block.Kind {
	case 4: // OUT_OF_RANGE
		for _, id := range block.GUIDs {
			delete(names.wsg.visible, id)
			delete(names.pending, id)
		}
	case 2, 3: // replacement CREATE, even if no longer a player
		delete(names.wsg.visible, block.GUID)
	case 0:
		if len(block.Masks) >= 4 && binary.LittleEndian.Uint32(block.Masks)&(1<<0x17) != 0 {
			delete(names.wsg.visible, block.GUID)
		}
	}
}

// A viewer may still be waiting for a name it queried during catch-up,
// before the approved opposing session began. Do not carry a lookup or
// authority across transfers. Instead, on the first independently proven
// CREATE in this visit, supply its local name even without a second query.
// The caller holds namesMu and has applied every block in the update.
func (world *worldWire) primeWSGOpponents(blocks []movementinfo.ObjectBlock, ready []uint64) []uint64 {
	n := world.followNames
	w := n.wsg
	if w == nil || !w.inMatch {
		return ready
	}
	for _, block := range blocks {
		id := block.GUID
		if block.ObjectType != 4 {
			continue
		}
		player, visible := w.player(id)
		if !visible || slices.Contains(ready, id) {
			continue
		}
		_, member := n.members[id]
		opponent := !member && wsgFaction(player.Race) != wsgFaction(n.self.Race)
		if _, pending := n.pending[id]; pending {
			ready = append(ready, id)
			if opponent {
				w.primed[id] = true
			}
			continue
		}
		if !opponent || w.primed[id] {
			continue
		}
		w.primed[id] = true
		_, reply, _ := world.recorded.lookup(opcode.CMSGNameQuery, binary.LittleEndian.AppendUint64(nil, id))
		if !positiveNameReply(id, reply) {
			ready = append(ready, id)
		}
	}
	return ready
}
