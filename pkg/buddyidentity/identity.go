// Package buddyidentity validates the explicitly selected buddy operating mode.
package buddyidentity

import (
	"errors"
	"os"
	"strconv"
)

const CompanionOwnerGUID uint64 = 3

// Identity binds observations and controls to the actual session character.
// OwnerGUID is zero only when independent mode was explicitly selected.
type Identity struct {
	SelfGUID  uint64
	OwnerGUID uint64
}

// Parse reads AGENT_WOW_CHARACTER_GUID and BUDDY_INDEPENDENT values. An absent
// mode retains companion behavior; invalid input never enables independence.
func Parse(characterGUID, independent string, configuredOwner ...string) (Identity, error) {
	self, err := strconv.ParseUint(characterGUID, 10, 64)
	if err != nil || self == 0 || self>>48 != 0 {
		return Identity{}, errors.New("AGENT_WOW_CHARACTER_GUID must identify a player")
	}
	owner := CompanionOwnerGUID
	switch independent {
	case "", "false":
	case "true":
		owner = 0
	default:
		return Identity{}, errors.New("BUDDY_INDEPENDENT must be true or false")
	}
	if len(configuredOwner) != 0 {
		if len(configuredOwner) != 1 {
			return Identity{}, errors.New("one explicit BUDDY_OWNER_GUID is required")
		}
		value, err := strconv.ParseUint(configuredOwner[0], 10, 64)
		if err != nil || strconv.FormatUint(value, 10) != configuredOwner[0] || ValidateFollowOwner(self, value) != nil {
			return Identity{}, errors.New("BUDDY_OWNER_GUID must be a canonical positive player GUID distinct from self")
		}
		// Only consumers opting into this argument gain a followed owner.
		// Other modules can retain their independent operating mode.
		owner = value
	}
	if self == owner {
		return Identity{}, errors.New("companion character must be distinct from its followed owner; independent mode requires BUDDY_INDEPENDENT=true")
	}
	return Identity{SelfGUID: self, OwnerGUID: owner}, nil
}

// ValidateFollowOwner checks identity only, without selecting follow behavior.
func ValidateFollowOwner(self, owner uint64) error {
	if self == 0 || self>>48 != 0 || owner == 0 || owner>>48 != 0 || uint32(owner) == 0 || owner == self {
		return errors.New("distinct current player and followed-owner GUIDs required")
	}
	return nil
}

// FromEnvironment is used by World and Actions, which share owner observations.
// LookupEnv preserves the difference between absent and malformed explicit input.
func FromEnvironment() (Identity, error) {
	self, independent := os.Getenv("AGENT_WOW_CHARACTER_GUID"), os.Getenv("BUDDY_INDEPENDENT")
	if owner, configured := os.LookupEnv("BUDDY_OWNER_GUID"); configured {
		return Parse(self, independent, owner)
	}
	return Parse(self, independent)
}

func (i Identity) Independent() bool { return i.SelfGUID != 0 && i.OwnerGUID == 0 }
