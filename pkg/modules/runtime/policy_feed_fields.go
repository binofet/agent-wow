package modrt

import (
	"fmt"
	"sort"
)

// A policy may ask for only the parts of an observation it reads, for any
// feed including the decision feed:
//
//	observe = { encounter = { fields = {
//	    spells = { each = { "known", "ready", "available", "cooldownMs" } },
//	    creatureTemplates = false,
//	    party = { keep = { "members" } },
//	} } }
//
// A section set to false is left out. { keep = {...} } keeps only those keys
// of the section's own object. { each = {...} } keeps only those keys in
// every record of a section that is a map or list of records. A section the
// declaration does not name is delivered whole, so a feed without fields, and
// every feed of a policy that never declares any, is unchanged. The fields
// follow the same rules as everyMs: a present observe table is the whole
// declaration, and a new policy revision gets every field until it declares
// otherwise. The observation names what was left out in observationFields.
//
// Which fields a policy needs is its own decision; the host only obeys. The
// identity fields the host itself checks are always delivered.
const (
	policyFieldSectionLimit = 64
	policyFieldKeyLimit     = 64
)

var policyFieldIdentity = map[string]bool{
	"sessionId": true, "selfGuid": true, "visitId": true, "available": true, "unavailableReason": true,
	"observationMethod": true, "hostOwned": true, "hostRequested": true, "observationFields": true,
}

type policyFieldRule struct {
	mode string          // "omitted", "keep" or "each"
	keys map[string]bool // for keep and each
}

// policyFeedFields is one feed's declaration. It is replaced whole on each
// declaration and never changed after, so readers may hold it without a lock.
type policyFeedFields map[string]policyFieldRule

// parsePolicyFields reads one feed's fields table. A section that cannot be
// honoured as written is delivered whole and named in problems.
func parsePolicyFields(value any) (policyFeedFields, []string) {
	table, ok := value.(map[string]any)
	if list, empty := value.([]any); empty && len(list) == 0 {
		table, ok = map[string]any{}, true
	}
	if !ok {
		return nil, []string{"fields must be a table keyed by section; delivering every field"}
	}
	if len(table) > policyFieldSectionLimit {
		return nil, []string{fmt.Sprintf("fields names more than %d sections; delivering every field", policyFieldSectionLimit)}
	}
	var problems []string
	out := policyFeedFields{}
	sections := make([]string, 0, len(table))
	for section := range table {
		sections = append(sections, section)
	}
	sort.Strings(sections)
	for _, section := range sections {
		if policyFieldIdentity[section] {
			problems = append(problems, section+": an identity field is always delivered")
			continue
		}
		switch spec := table[section].(type) {
		case bool:
			if spec {
				continue // true asks for the whole section, which is the default
			}
			out[section] = policyFieldRule{mode: "omitted"}
		case map[string]any:
			keep, hasKeep := spec["keep"]
			each, hasEach := spec["each"]
			if hasKeep == hasEach || len(spec) != 1 {
				problems = append(problems, section+": give exactly one of keep or each; delivering it whole")
				continue
			}
			mode, list := "keep", keep
			if hasEach {
				mode, list = "each", each
			}
			keys, err := policyFieldKeys(list)
			if err != "" {
				problems = append(problems, section+": "+err+"; delivering it whole")
				continue
			}
			out[section] = policyFieldRule{mode: mode, keys: keys}
		default:
			problems = append(problems, section+": must be false or a table with keep or each; delivering it whole")
		}
	}
	if len(out) == 0 {
		out = nil
	}
	return out, problems
}

func policyFieldKeys(value any) (map[string]bool, string) {
	list, ok := value.([]any)
	if !ok {
		if table, empty := value.(map[string]any); empty && len(table) == 0 {
			list, ok = nil, true
		}
	}
	if !ok {
		return nil, "the key list must be a list of names"
	}
	if len(list) > policyFieldKeyLimit {
		return nil, fmt.Sprintf("more than %d keys", policyFieldKeyLimit)
	}
	keys := make(map[string]bool, len(list))
	for _, item := range list {
		name, ok := item.(string)
		if !ok || name == "" {
			return nil, "every key must be a nonempty name"
		}
		keys[name] = true
	}
	return keys, ""
}

// filtered is the observation Lua receives: what the declaration leaves out
// is removed, and observationFields names it. The read observation is not
// changed; the host's own checks, control mode and the recorder keep it
// whole. A section whose shape does not suit its rule, or that is absent, is
// delivered as it is and not named.
func (fields policyFeedFields) filtered(observed map[string]any) map[string]any {
	if len(fields) == 0 || observed == nil {
		return observed
	}
	out := make(map[string]any, len(observed)+1)
	for key, value := range observed {
		out[key] = value
	}
	applied := map[string]any{}
	for section, rule := range fields {
		value, present := out[section]
		if !present {
			continue
		}
		switch rule.mode {
		case "omitted":
			delete(out, section)
			applied[section] = "omitted"
		case "keep":
			if object, ok := value.(map[string]any); ok {
				out[section] = onlyKeys(object, rule.keys)
				applied[section] = "keep"
			}
		case "each":
			switch records := value.(type) {
			case map[string]any:
				kept := make(map[string]any, len(records))
				for id, record := range records {
					if object, ok := record.(map[string]any); ok {
						record = onlyKeys(object, rule.keys)
					}
					kept[id] = record
				}
				out[section], applied[section] = kept, "each"
			case []any:
				kept := make([]any, len(records))
				for i, record := range records {
					if object, ok := record.(map[string]any); ok {
						record = onlyKeys(object, rule.keys)
					}
					kept[i] = record
				}
				out[section], applied[section] = kept, "each"
			}
		}
	}
	if len(applied) != 0 {
		out["observationFields"] = applied
	}
	return out
}

func onlyKeys(object map[string]any, keys map[string]bool) map[string]any {
	kept := make(map[string]any, len(keys))
	for key := range keys {
		if value, present := object[key]; present {
			kept[key] = value
		}
	}
	return kept
}
