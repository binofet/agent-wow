package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
)

// Presentation transforms are local renderer inputs. They never change World
// observations, the buddy's policy, or its real equipment/enchantments.
type viewPresentation struct {
	gear, enchants string
	players        map[uint64]viewPlayerPresentation
}

type viewPlayerPresentation struct {
	Gear     string                          `json:"gear,omitempty"`
	Enchants string                          `json:"enchants,omitempty"`
	Slots    map[string]viewSlotPresentation `json:"slots,omitempty"`
}

type viewSlotPresentation struct {
	EntryID           *uint32 `json:"entryId,omitempty"`
	PackedEnchantment *uint32 `json:"packedEnchantment,omitempty"`
}

func validPresentationMode(mode string, optional bool) bool {
	return mode == "normal" || mode == "hide" || optional && mode == ""
}

func loadPresentation(gear, enchants, path string) (viewPresentation, error) {
	result := viewPresentation{gear: gear, enchants: enchants}
	if !validPresentationMode(gear, false) || !validPresentationMode(enchants, false) {
		return result, errors.New("--gear and --enchants require normal or hide")
	}
	if path == "" {
		return result, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return result, err
	}
	defer f.Close()
	// Limit operator configuration, independent of network snapshot bounds.
	raw, err := io.ReadAll(io.LimitReader(f, 64*1024+1))
	if err != nil {
		return result, err
	}
	if len(raw) > 64*1024 {
		return result, errors.New("presentation config exceeds 64 KiB")
	}
	return decodePresentation(result, raw)
}

func decodePresentation(result viewPresentation, raw []byte) (viewPresentation, error) {
	var config struct {
		Version int                               `json:"version"`
		Players map[string]viewPlayerPresentation `json:"players"`
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&config); err != nil {
		return result, fmt.Errorf("invalid presentation config: %w", err)
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return result, errors.New("presentation config must contain one JSON object")
	}
	if config.Version != 1 {
		return result, errors.New("presentation config requires version 1")
	}
	result.players = make(map[uint64]viewPlayerPresentation)
	for key, style := range config.Players {
		guid, err := strconv.ParseUint(key, 10, 64)
		if err != nil || guid == 0 || guid>>48 != 0 || uint32(guid) == 0 || strconv.FormatUint(guid, 10) != key {
			return result, fmt.Errorf("invalid presentation player GUID %q", key)
		}
		if !validPresentationMode(style.Gear, true) || !validPresentationMode(style.Enchants, true) {
			return result, fmt.Errorf("player %s requires normal or hide visibility", key)
		}
		for slot := range style.Slots {
			index, err := strconv.Atoi(slot)
			if err != nil || index < 0 || index >= 19 || strconv.Itoa(index) != slot {
				return result, fmt.Errorf("invalid presentation slot %q for player %s", slot, key)
			}
		}
		result.players[guid] = style
	}
	return result, nil
}

func (p viewPresentation) character(observed ViewCharacter) ViewCharacter {
	rendered := observed
	style := p.players[observed.GUID]
	gear, enchants := p.gear, p.enchants
	if style.Gear != "" {
		gear = style.Gear
	}
	if style.Enchants != "" {
		enchants = style.Enchants
	}
	for slot, override := range style.Slots {
		index, _ := strconv.Atoi(slot) // config was validated before opening a viewer
		if override.EntryID != nil {
			rendered.VisibleItems[index] = *override.EntryID
			rendered.VisibleItemsKnown[index] = true
		}
		if override.PackedEnchantment != nil {
			rendered.VisibleEnchantments[index] = *override.PackedEnchantment
			rendered.VisibleEnchantmentsKnown[index] = true
		}
	}
	for slot := range rendered.VisibleItems {
		if gear == "hide" {
			rendered.VisibleItems[slot] = 0
			rendered.VisibleItemsKnown[slot] = true
		}
		if gear == "hide" || enchants == "hide" {
			rendered.VisibleEnchantments[slot] = 0
			rendered.VisibleEnchantmentsKnown[slot] = true
		}
	}
	return rendered
}

func (p viewPresentation) frame(observed liveFrame) liveFrame {
	rendered := observed
	rendered.actor = p.character(observed.actor)
	rendered.scene = make(map[uint64]liveSceneUnit, len(observed.scene))
	for guid, unit := range observed.scene {
		if unit.player {
			unit.character = p.character(unit.character)
		}
		rendered.scene[guid] = unit
	}
	return rendered
}
