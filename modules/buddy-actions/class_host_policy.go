package buddyactions

import (
	"bytes"
	"context"
	"encoding/json"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"slices"
	"strconv"
)

type practiceClassProfile struct {
	Available bool   `json:"available"`
	Scenario  string `json:"scenario"`
	Combat    string `json:"combat"`
	PowerType uint32 `json:"powerType"`
}

// Defaults are selected by the class's Lua policy. An active accepted goal
// retains its scenario; changing a default cannot reinterpret its old receipts.
func (s *Service) practiceClassProfileLocked(ctx context.Context, w *worldv1.SnapshotResponse) practiceClassProfile {
	p := w.GetSelf()
	if p == nil || !p.ClassKnown || p.Guid != s.selfGUID {
		return practiceClassProfile{}
	}
	observed := map[uint32]bool{}
	for _, rank := range s.learnedContractsLocked() {
		if rank.Family != 0 {
			observed[rank.Family] = true
		}
	}
	ids := make([]uint32, 0, len(observed))
	for family := range observed {
		ids = append(ids, family)
	}
	slices.Sort(ids)
	families := make([]any, 0, len(ids))
	for _, family := range ids {
		families = append(families, family)
	}
	input := map[string]any{"sessionId": s.sessionID, "selfGuid": strconv.FormatUint(s.selfGUID, 10), "selection": "practice_profile", "knownFamilies": families, "self": map[string]any{"guid": strconv.FormatUint(p.Guid, 10), "classKnown": p.ClassKnown, "classId": p.ClassId}}
	if s.state.Practicing && s.practiceScenario != "" {
		input["acceptedScenario"] = s.practiceScenario
	}
	result := s.starterSpells.decide(ctx, input, s.behavior)
	if result == nil {
		return practiceClassProfile{}
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return practiceClassProfile{}
	}
	var selected struct {
		Available bool    `json:"available"`
		Scenario  string  `json:"scenario"`
		Combat    string  `json:"combat"`
		PowerType *uint32 `json:"powerType"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&selected) != nil || !selected.Available || (selected.Scenario != "northshire" && selected.Scenario != "coldridge") ||
		(selected.Combat != "melee" && selected.Combat != "caster") || selected.PowerType == nil || *selected.PowerType > 6 {
		return practiceClassProfile{}
	}
	profile := practiceClassProfile{Available: true, Scenario: selected.Scenario, Combat: selected.Combat, PowerType: *selected.PowerType}
	// This is the identity of an already accepted native task, not another
	// gameplay default for a later export to rewrite.
	if s.state.Practicing && s.practiceScenario != "" {
		profile.Scenario = s.practiceScenario
	}
	return profile
}
