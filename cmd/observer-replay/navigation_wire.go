package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/agent-wow/agent-wow/pkg/buddynav"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

const (
	navigationAddonPrefix    = "WBNAV\t"
	navigationChatWhisper    = 0x07
	navigationLanguageAddon  = 0xffffffff
	navigationAddonTextLimit = 255
)

// navigationWire handles self-addressed addon messages on the synthetic realm.
// Like navigationEditor, it is called only from the serialized viewer loop.
type navigationWire struct {
	editor *navigationEditor
	player ViewCharacter
}

func (n *navigationWire) handle(ctx context.Context, body []byte, world *worldWire) (bool, error) {
	if n == nil || n.editor == nil {
		return false, nil
	}
	message, accepted, parseErr := readNavigationWhisper(body, n.player.Name)
	if !accepted {
		return false, nil
	}
	var snapshot navigationEditorSnapshot
	if parseErr == nil {
		snapshot, parseErr = n.command(ctx, message)
	}
	if ctx.Err() != nil {
		return true, ctx.Err()
	}
	if parseErr != nil {
		return true, world.write(opcode.SMSGMessagechat, navigationWhisper(n.player.GUID, "X|"+parseErr.Error()))
	}
	for _, frame := range navigationWireFrames(snapshot) {
		if err := ctx.Err(); err != nil {
			return true, err
		}
		if err := world.write(opcode.SMSGMessagechat, navigationWhisper(n.player.GUID, frame)); err != nil {
			return true, err
		}
	}
	return true, nil
}

// nameQuery answers only the synthetic viewer's own identity. The stock chat
// client can request the sender's cached name before raising CHAT_MSG_ADDON.
func (n *navigationWire) nameQuery(body []byte, world *worldWire) (bool, error) {
	if n == nil || !validViewerCharacter(n.player) || !validCharacterName(n.player.Name) ||
		len(body) != 8 || binary.LittleEndian.Uint64(body) != n.player.GUID {
		return false, nil
	}
	packet := append(packedGUID(n.player.GUID), 0) // found
	packet = append(packet, n.player.Name...)
	packet = append(packet, 0, 0, n.player.Race, n.player.Gender, n.player.Class, 0)
	return true, world.write(opcode.SMSGNameQueryResponse, packet)
}

func readNavigationWhisper(body []byte, player string) (string, bool, error) {
	if len(body) < 8 || binary.LittleEndian.Uint32(body) != navigationChatWhisper ||
		binary.LittleEndian.Uint32(body[4:]) != navigationLanguageAddon {
		return "", false, nil
	}
	target, rest, ok := bytes.Cut(body[8:], []byte{0})
	if !ok || player == "" || !strings.EqualFold(string(target), player) || !bytes.HasPrefix(rest, []byte(navigationAddonPrefix)) {
		return "", false, nil
	}
	text, trailing, ok := bytes.Cut(rest, []byte{0})
	if !ok || len(trailing) != 0 || len(text) > navigationAddonTextLimit {
		return "", true, errors.New("invalid navigation addon whisper framing")
	}
	message := string(text[len(navigationAddonPrefix):])
	for _, b := range []byte(message) {
		if b < 0x20 || b > 0x7e {
			return "", true, errors.New("invalid navigation addon command characters")
		}
	}
	return message, true, nil
}

func navigationWhisper(player uint64, frame string) []byte {
	text := navigationAddonPrefix + navigationWireText(frame, navigationAddonTextLimit-len(navigationAddonPrefix))
	packet := binary.LittleEndian.AppendUint32([]byte{navigationChatWhisper}, navigationLanguageAddon)
	packet = binary.LittleEndian.AppendUint64(packet, player) // sender GUID
	packet = binary.LittleEndian.AppendUint32(packet, 0)      // chat flags
	packet = binary.LittleEndian.AppendUint64(packet, player) // receiver GUID
	packet = binary.LittleEndian.AppendUint32(packet, uint32(len(text)+1))
	packet = append(packet, text...)
	return append(packet, 0, 0) // string terminator and chat tag
}

func navigationWireText(text string, budget int) string {
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, text)
	if len(text) > budget {
		for !utf8.RuneStart(text[budget]) {
			budget--
		}
		text = text[:budget]
	}
	return text
}

func (n *navigationWire) command(ctx context.Context, message string) (navigationEditorSnapshot, error) {
	switch message {
	case "F":
		return n.editor.snapshot(), nil
	case "A":
		return n.editor.apply(ctx, "edit-"+time.Now().UTC().Format("20060102-150405.000000000"))
	case "U":
		return n.editor.undo(ctx)
	}
	fields := strings.Split(message, "|")
	if len(fields) != 4 || fields[0] != "P" || fields[2] == "" && fields[3] == "" {
		return navigationEditorSnapshot{}, errors.New("unknown navigation command or missing polygon edit")
	}
	ref, ok := navigationWireNumber(fields[1], 64)
	if !ok || ref == 0 {
		return navigationEditorSnapshot{}, errors.New("invalid navigation polygon reference")
	}
	var edit buddynav.DebugPolyEdit
	if fields[2] != "" {
		flags, ok := navigationWireNumber(fields[2], 16)
		if !ok {
			return navigationEditorSnapshot{}, errors.New("polygon flags must be in [0,65535]")
		}
		value := uint16(flags)
		edit.Flags = &value
	}
	if fields[3] != "" {
		area, ok := navigationWireNumber(fields[3], 6)
		if !ok {
			return navigationEditorSnapshot{}, errors.New("polygon area must be in [0,63]")
		}
		value := uint8(area)
		edit.Area = &value
	}
	return n.editor.previewMaterialized(ctx, func(ctx context.Context, root, output string, source *buddynav.DebugScene, label string) error {
		binding, err := navigationWireBinding(source, n.editor.baseline, fields[1])
		if err != nil {
			return err
		}
		binding.Flags, binding.Area = edit.Flags, edit.Area
		_, err = buddynav.ApplyDebugRevision(ctx, root, output, source.AssetID, buddynav.DebugRevision{
			AssetID: source.AssetID, Label: label, Polygons: []buddynav.DebugPolyEdit{binding},
		})
		return err
	})
}

func navigationWireNumber(raw string, width int) (uint64, bool) {
	n, err := strconv.ParseUint(raw, 10, width)
	return n, err == nil && strconv.FormatUint(n, 10) == raw
}

func navigationWireBinding(source, baseline *buddynav.DebugScene, ref string) (buddynav.DebugPolyEdit, error) {
	// References sent by Lua name the recorded geometry in its installed
	// Data.lua. Resolve that identity first, and use the current source hash.
	for _, scene := range []*buddynav.DebugScene{baseline, source} {
		if scene == nil {
			continue
		}
		for _, p := range scene.Polygons {
			if p.Ref != ref {
				continue
			}
			for _, tile := range source.Tiles {
				if tile.ID == p.Tile {
					return buddynav.DebugPolyEdit{Tile: tile.ID, File: tile.File, Hash: tile.Hash, Index: p.Index}, nil
				}
			}
		}
	}
	return buddynav.DebugPolyEdit{}, errors.New("polygon is outside the current local navigation capture")
}

func navigationWireFrames(snapshot navigationEditorSnapshot) []string {
	frames := []string{fmt.Sprintf("B|%s|%s|%s", snapshot.Mode, snapshot.Label, snapshot.Message)}
	if snapshot.Scene == nil {
		return append(frames, "E")
	}
	type polygonID struct {
		tile  string
		index int
	}
	original := map[polygonID]buddynav.DebugPolygon{}
	if snapshot.Baseline != nil {
		for _, polygon := range snapshot.Baseline.Polygons {
			original[polygonID{polygon.Tile, polygon.Index}] = polygon
		}
	}
	for _, polygon := range snapshot.Scene.Polygons {
		if old, ok := original[polygonID{polygon.Tile, polygon.Index}]; ok && (old.Flags != polygon.Flags || old.Area != polygon.Area) {
			frames = append(frames, fmt.Sprintf("G|%s|%d|%d", old.Ref, polygon.Flags, polygon.Area))
		}
	}
	for _, route := range snapshot.Scene.Routes {
		name := strings.ReplaceAll(route.Name, "|", "/")
		frames = append(frames, fmt.Sprintf("Q|%s|%d|%s", name, len(route.Corridor), route.Status))
		for _, ref := range route.Corridor {
			frames = append(frames, "C|"+name+"|"+ref)
		}
		for _, p := range route.Funnel {
			frames = append(frames, fmt.Sprintf("T|%s|%s|%s|%s", name, navigationWireCoordinate(p[0]), navigationWireCoordinate(p[1]), navigationWireCoordinate(p[2])))
		}
		if route.PlannerRefusal != "" {
			frames = append(frames, "R|"+name+"|"+route.PlannerRefusal)
		}
	}
	return append(frames, "E")
}

func navigationWireCoordinate(v float32) string {
	return strconv.FormatFloat(float64(v), 'g', -1, 32)
}
