package gamecatalog

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"io"
	"strconv"
	"sync"
)

// The maintained build-12340 reference identifies effects, never live ownership.
//
//go:embed enchantment-reference.json.gz
var socketGemReference []byte

type SocketGemReference struct {
	EnchantmentID, Color, RequiredLevel, RequiredSkill, RequiredSkillRank uint32
}

var socketGemOnce sync.Once
var socketGems map[string]struct{ Color, EnchantmentID, MaxCountInventory, MaxCountItem uint32 }
var socketEnchants map[string]struct{ GemItemID, ConditionID, RequiredLevel, RequiredSkill, RequiredSkillRank uint32 }

func LookupSocketGem(item, property uint32) (SocketGemReference, bool) {
	socketGemOnce.Do(func() {
		sum := sha256.Sum256(socketGemReference)
		if hex.EncodeToString(sum[:]) != "f5dc103421bfc42c1f4f5d3263de02dcbfde7351ec8badfd3196825108fd388f" {
			return
		}
		z, err := gzip.NewReader(bytes.NewReader(socketGemReference))
		if err != nil {
			return
		}
		defer z.Close()
		raw, err := io.ReadAll(io.LimitReader(z, 32<<20))
		if err != nil {
			return
		}
		var data struct {
			SchemaVersion, Build int
			Tables               struct {
				Gems     map[string]struct{ Color, EnchantmentID, MaxCountInventory, MaxCountItem uint32 }                   `json:"GemProperties"`
				Enchants map[string]struct{ GemItemID, ConditionID, RequiredLevel, RequiredSkill, RequiredSkillRank uint32 } `json:"SpellItemEnchantment"`
			}
		}
		if json.Unmarshal(raw, &data) != nil || data.SchemaVersion != 1 || data.Build != 12340 {
			return
		}
		socketGems, socketEnchants = data.Tables.Gems, data.Tables.Enchants
	})
	g, ok := socketGems[strconv.FormatUint(uint64(property), 10)]
	e, known := socketEnchants[strconv.FormatUint(uint64(g.EnchantmentID), 10)]
	// Meta, profession/unique-limited and unknown-color gems are deliberately out
	// of this ordinary slice. Color mismatch among normal sockets is legal.
	if !ok || !known || e.GemItemID != item || g.Color == 0 || g.Color&^uint32(14) != 0 ||
		g.MaxCountInventory != 0 || g.MaxCountItem != 0 || e.ConditionID != 0 || g.EnchantmentID == 0 {
		return SocketGemReference{}, false
	}
	return SocketGemReference{g.EnchantmentID, g.Color, e.RequiredLevel, e.RequiredSkill, e.RequiredSkillRank}, true
}
