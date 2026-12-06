package gamecatalog

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"strconv"
	"sync"
)

const EnchantmentReferenceSHA256 = "f5dc103421bfc42c1f4f5d3263de02dcbfde7351ec8badfd3196825108fd388f"

var enhancementRowsOnce sync.Once
var enhancementRows struct {
	SchemaVersion, Build int
	Scope                string
	Tables               map[string]map[string]json.RawMessage
}

func loadEnhancementRows() {
	enhancementRowsOnce.Do(func() {
		sum := sha256.Sum256(socketGemReference)
		if hex.EncodeToString(sum[:]) != EnchantmentReferenceSHA256 {
			return
		}
		z, e := gzip.NewReader(bytes.NewReader(socketGemReference))
		if e != nil {
			return
		}
		defer z.Close()
		raw, e := io.ReadAll(io.LimitReader(z, 32<<20))
		if e != nil {
			return
		}
		if json.Unmarshal(raw, &enhancementRows) != nil || enhancementRows.SchemaVersion != 1 || enhancementRows.Build != 12340 {
			enhancementRows.Tables = nil
		}
	})
}

// These are immutable pinned client definitions, not realm override, instance
// ownership, active effect, eligibility, arithmetic or item preference evidence.
func EnchantmentReferenceInfo() (uint32, string, string, bool) {
	loadEnhancementRows()
	return uint32(enhancementRows.Build), EnchantmentReferenceSHA256, enhancementRows.Scope, enhancementRows.Tables != nil
}
func LookupEnhancementReference(table string, id uint32) (map[string]any, bool) {
	loadEnhancementRows()
	if id == 0 {
		return nil, false
	}
	switch table {
	case "SpellItemEnchantment", "ItemRandomProperties", "ItemRandomSuffix", "GemProperties", "SpellItemEnchantmentCondition":
	default:
		return nil, false
	}
	raw, ok := enhancementRows.Tables[table][strconv.FormatUint(uint64(id), 10)]
	if !ok {
		return nil, false
	}
	var row map[string]any
	if json.Unmarshal(raw, &row) != nil {
		return nil, false
	}
	return row, true
}
