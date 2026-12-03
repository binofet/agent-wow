package buddynav

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// DebugRevision describes edits against the original tiles of one local asset
// set. Costs are query preferences. Bound volumes paint existing polygon areas.
type DebugRevision struct {
	AssetID    string             `json:"assetId"`
	Label      string             `json:"label,omitempty"`
	Polygons   []DebugPolyEdit    `json:"polygons,omitempty"`
	Extrusions []DebugExtrudeEdit `json:"extrusions,omitempty"`
	Costs      []DebugAreaCost    `json:"costs,omitempty"`
	Volumes    []DebugVolume      `json:"volumes,omitempty"`
	Links      []DebugLink        `json:"links,omitempty"`
}

type DebugPolyEdit struct {
	Tile  string  `json:"tile"`
	File  string  `json:"file"`
	Hash  string  `json:"hash"`
	Index int     `json:"index"`
	Flags *uint16 `json:"flags,omitempty"`
	Area  *uint8  `json:"area,omitempty"`
}

type DebugAreaCost struct {
	Area uint8   `json:"area"`
	Cost float32 `json:"cost"`
}

func (c DebugAreaCost) Valid() bool {
	return c.Area < 64 && finite(c.Cost) && c.Cost >= 1 && c.Cost <= 1000
}

type DebugVolume struct {
	Label string            `json:"label,omitempty"`
	Min   [3]float32        `json:"min"`
	Max   [3]float32        `json:"max"`
	Area  uint8             `json:"area"`
	Tiles []DebugVolumeTile `json:"tiles,omitempty"`
}

type DebugVolumeTile struct {
	Tile string `json:"tile"`
	File string `json:"file"`
	Hash string `json:"hash"`
}

type DebugLink struct {
	Label         string     `json:"label,omitempty"`
	From          [3]float32 `json:"from"`
	To            [3]float32 `json:"to"`
	Radius        float32    `json:"radius"`
	Bidirectional bool       `json:"bidirectional"`
}

type DebugApplyFile struct {
	File         string `json:"file"`
	OriginalHash string `json:"originalHash"`
	Hash         string `json:"hash"`
	Edits        int    `json:"edits"`
}

type DebugApplyDrafts struct {
	Costs   int `json:"costs"`
	Volumes int `json:"volumes"`
	Links   int `json:"links"`
}

type DebugApplyResult struct {
	OutputDir      string           `json:"outputDir"`
	Files          []DebugApplyFile `json:"files"`
	Drafts         DebugApplyDrafts `json:"drafts"`
	AppliedVolumes int              `json:"appliedVolumes"`
}

// ApplyDebugRevision creates an offline planner data directory. It owns only
// the new output directory and writes changed tiles there. The unchanged assets
// are links to the base, which must remain available. The revision manifest is
// written last and records operations that were omitted from the asset export.
func ApplyDebugRevision(ctx context.Context, baseDir, outputDir, assetID string, revision DebugRevision) (DebugApplyResult, error) {
	if assetID == "" || revision.AssetID != assetID {
		return DebugApplyResult{}, errors.New("navigation revision does not match the base asset ID")
	}
	for _, cost := range revision.Costs {
		if !cost.Valid() {
			return DebugApplyResult{}, errors.New("Detour preview cost must be in [1,1000] for area 0 through 63")
		}
	}
	type polygonKey struct {
		file  string
		index int
	}
	seen := make(map[polygonKey]bool)
	for _, edit := range revision.Polygons {
		if !debugTileBinding(edit.File, edit.Hash) ||
			edit.Index < 0 || edit.Flags == nil && edit.Area == nil || edit.Area != nil && *edit.Area > 63 {
			return DebugApplyResult{}, errors.New("invalid navigation polygon edit")
		}
		key := polygonKey{edit.File, edit.Index}
		if seen[key] {
			return DebugApplyResult{}, fmt.Errorf("duplicate navigation polygon edit for %s index %d", edit.File, edit.Index)
		}
		seen[key] = true
	}
	if err := ctx.Err(); err != nil {
		return DebugApplyResult{}, err
	}
	base, err := mapDataDirectory(baseDir)
	if err != nil {
		return DebugApplyResult{}, err
	}
	result := DebugApplyResult{
		Files:  []DebugApplyFile{},
		Drafts: DebugApplyDrafts{Costs: len(revision.Costs), Links: len(revision.Links)},
	}
	byPolygon := make(map[polygonKey]DebugPolyEdit)
	for i, volume := range revision.Volumes {
		if len(volume.Tiles) == 0 {
			result.Drafts.Volumes++
			continue
		}
		volumeEdits, err := debugVolumeAreaEdits(ctx, base, volume)
		if err != nil {
			return DebugApplyResult{}, fmt.Errorf("navigation volume %d: %w", i+1, err)
		}
		for _, edit := range volumeEdits {
			byPolygon[polygonKey{edit.File, edit.Index}] = edit
		}
		result.AppliedVolumes++
	}
	// Later volumes win over earlier volumes. Explicit edit fields win over
	// volume painting on the same polygon, without discarding its other fields.
	for _, edit := range revision.Polygons {
		key := polygonKey{edit.File, edit.Index}
		if volumeEdit, ok := byPolygon[key]; ok && edit.Area == nil {
			edit.Area = volumeEdit.Area
		}
		byPolygon[key] = edit
	}
	edits := make(map[string][]DebugPolyEdit)
	for _, edit := range byPolygon {
		edits[edit.File] = append(edits[edit.File], edit)
	}
	for _, group := range edits {
		sort.Slice(group, func(i, j int) bool { return group[i].Index < group[j].Index })
	}
	extrusions := make(map[string][]DebugExtrudeEdit)
	for _, edit := range revision.Extrusions {
		if !debugTileBinding(edit.File, edit.Hash) || edit.Index < 0 || edit.Detail < 0 || edit.Edge < 0 {
			return DebugApplyResult{}, errors.New("invalid navigation extrusion binding")
		}
		extrusions[edit.File] = append(extrusions[edit.File], edit)
	}
	output, err := debugOutputDir(base, outputDir)
	if err != nil {
		return DebugApplyResult{}, err
	}
	result.OutputDir = output
	entries, err := os.ReadDir(filepath.Join(base, "mmaps"))
	if err != nil {
		return DebugApplyResult{}, err
	}
	if err := os.Mkdir(output, 0700); err != nil {
		return DebugApplyResult{}, fmt.Errorf("create new navigation version: %w", err)
	}
	complete := false
	defer func() {
		if !complete {
			_ = os.RemoveAll(output)
		}
	}()
	for _, dir := range []string{"maps", "vmaps"} {
		if err := os.Symlink(filepath.Join(base, dir), filepath.Join(output, dir)); err != nil {
			return DebugApplyResult{}, err
		}
	}
	if err := os.Mkdir(filepath.Join(output, "mmaps"), 0700); err != nil {
		return DebugApplyResult{}, err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return DebugApplyResult{}, err
		}
		name := entry.Name()
		if !debugMeshFile(name, ".mmap", 3) && !debugMeshFile(name, ".mmtile", 7) {
			continue
		}
		source, target := filepath.Join(base, "mmaps", name), filepath.Join(output, "mmaps", name)
		info, err := os.Stat(source)
		if err != nil {
			return DebugApplyResult{}, err
		}
		if !info.Mode().IsRegular() {
			return DebugApplyResult{}, fmt.Errorf("navigation asset %s must be a regular file", name)
		}
		group := edits[name]
		if len(group) == 0 && len(extrusions[name]) == 0 {
			if err := os.Symlink(source, target); err != nil {
				return DebugApplyResult{}, err
			}
			continue
		}
		file, err := debugApplyTile(ctx, source, target, group, extrusions[name])
		if err != nil {
			return DebugApplyResult{}, fmt.Errorf("apply navigation edits to %s: %w", name, err)
		}
		result.Files = append(result.Files, file)
		delete(edits, name)
		delete(extrusions, name)
	}
	if len(edits) != 0 || len(extrusions) != 0 {
		return DebugApplyResult{}, errors.New("a navigation edit references a tile missing from the base")
	}
	if err := ctx.Err(); err != nil {
		return DebugApplyResult{}, err
	}
	manifest, err := json.MarshalIndent(struct {
		Revision DebugRevision    `json:"revision"`
		Result   DebugApplyResult `json:"result"`
	}{revision, result}, "", "  ")
	if err != nil {
		return DebugApplyResult{}, err
	}
	if err := os.WriteFile(filepath.Join(output, "revision.json"), append(manifest, '\n'), 0600); err != nil {
		return DebugApplyResult{}, err
	}
	complete = true
	return result, nil
}

func debugOutputDir(base, name string) (string, error) {
	if name == "" {
		return "", errors.New("a new navigation output directory is required")
	}
	absolute, err := filepath.Abs(name)
	if err != nil {
		return "", err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(absolute))
	if err != nil {
		return "", err
	}
	output := filepath.Join(parent, filepath.Base(absolute))
	for _, dir := range []string{".", "maps", "mmaps", "vmaps"} {
		protected, err := filepath.EvalSymlinks(filepath.Join(base, dir))
		if err != nil {
			return "", err
		}
		relative, err := filepath.Rel(protected, output)
		if err != nil {
			return "", err
		}
		if relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return "", errors.New("navigation output must be outside the base asset directories")
		}
	}
	return output, nil
}

func debugMeshFile(name, extension string, minDigits int) bool {
	stem, ok := strings.CutSuffix(name, extension)
	return ok && len(stem) >= minDigits && strings.IndexFunc(stem, func(c rune) bool { return c < '0' || c > '9' }) == -1
}

func debugTileBinding(file, hash string) bool {
	if len(hash) != sha256.Size*2 || !debugMeshFile(file, ".mmtile", 7) {
		return false
	}
	digest, err := hex.DecodeString(hash)
	return err == nil && len(digest) == sha256.Size
}

func debugApplyTile(ctx context.Context, source, target string, edits []DebugPolyEdit, extrusions []DebugExtrudeEdit) (DebugApplyFile, error) {
	data, err := readBounded(source, 32<<20)
	if err != nil {
		return DebugApplyFile{}, err
	}
	original := fmt.Sprintf("%x", sha256.Sum256(data))
	body, err := tileBody(data)
	if err != nil {
		return DebugApplyFile{}, err
	}
	if err := debugExtrusionGroundSources(body, extrusions); err != nil {
		return DebugApplyFile{}, err
	}
	if err := debugEditTileBody(body, original, edits); err != nil {
		return DebugApplyFile{}, err
	}
	if len(extrusions) > 0 {
		newBody, err := debugExtrudeTile(ctx, body, original, extrusions)
		if err != nil {
			return DebugApplyFile{}, err
		}
		data = append(data[:56:56], newBody...)
		binary.LittleEndian.PutUint32(data[12:], uint32(len(newBody)))
	}
	if err := os.WriteFile(target, data, 0600); err != nil {
		return DebugApplyFile{}, err
	}
	return DebugApplyFile{
		File: filepath.Base(source), OriginalHash: original, Hash: fmt.Sprintf("%x", sha256.Sum256(data)), Edits: len(edits) + len(extrusions),
	}, nil
}

func debugEditTileBody(body []byte, hash string, edits []DebugPolyEdit) error {
	tile, err := debugDetourLayout(body)
	if err != nil {
		return err
	}
	for _, edit := range edits {
		if !strings.EqualFold(hash, edit.Hash) || tile.id != edit.Tile || edit.Index >= tile.polygons {
			return fmt.Errorf("tile identity, base hash, or polygon index %d does not match", edit.Index)
		}
		poly, err := tile.groundPolygon(edit.Index)
		if err != nil {
			return err
		}
		if poly == nil {
			return fmt.Errorf("polygon index %d is not a ground polygon", edit.Index)
		}
		if edit.Flags != nil {
			binary.LittleEndian.PutUint16(poly[28:], *edit.Flags)
		}
		if edit.Area != nil {
			poly[31] = poly[31]&0xc0 | *edit.Area
		}
	}
	return nil
}

type debugDetourTile struct {
	id          string
	body        []byte
	polygonBase int
	polygons    int
	vertices    int
}

const debugDetourHeaderSize, debugDetourVertexSize, debugDetourPolygonSize = 100, 12, 32

func debugDetourLayout(body []byte) (debugDetourTile, error) {
	// The Detour 7 header is followed by xyz float32 vertices and 32-byte
	// polygon records. Modify the original file bytes before AddTile can fill
	// its dynamic links. All other asset data remains byte-identical.
	if len(body) < debugDetourHeaderSize {
		return debugDetourTile{}, errors.New("navigation Detour tile header is truncated")
	}
	u32 := func(i int) uint32 { return binary.LittleEndian.Uint32(body[i:]) }
	id := fmt.Sprintf("%d/%d/%d", int32(u32(8)), int32(u32(12)), int32(u32(16)))
	count, verts := uint64(u32(24)), uint64(u32(28))
	start := debugDetourHeaderSize + verts*debugDetourVertexSize
	if count == 0 || verts == 0 || start+count*debugDetourPolygonSize > uint64(len(body)) {
		return debugDetourTile{}, errors.New("invalid Detour tile vertex or polygon range")
	}
	return debugDetourTile{id, body, int(start), int(count), int(verts)}, nil
}

func (d debugDetourTile) groundPolygon(index int) ([]byte, error) {
	at := d.polygonBase + index*debugDetourPolygonSize
	poly := d.body[at : at+debugDetourPolygonSize]
	if poly[31]>>6 != 0 {
		return nil, nil
	}
	if poly[30] < 3 || poly[30] > 6 {
		return nil, fmt.Errorf("ground polygon index %d has an invalid vertex count", index)
	}
	for i := range int(poly[30]) {
		if int(binary.LittleEndian.Uint16(poly[4+i*2:])) >= d.vertices {
			return nil, fmt.Errorf("ground polygon index %d has an invalid vertex", index)
		}
	}
	return poly, nil
}

// DebugVolumeAreaEdits resolves a bounded world-space box to hash-bound ground
// polygon area changes. A polygon is selected when the centroid of its Detour
// vertices is inside the box. This changes area IDs without changing topology.
func DebugVolumeAreaEdits(ctx context.Context, baseDir string, volume DebugVolume) ([]DebugPolyEdit, error) {
	base, err := mapDataDirectory(baseDir)
	if err != nil {
		return nil, err
	}
	return debugVolumeAreaEdits(ctx, base, volume)
}

func debugVolumeAreaEdits(ctx context.Context, base string, volume DebugVolume) ([]DebugPolyEdit, error) {
	if volume.Area > 63 || len(volume.Tiles) == 0 {
		return nil, errors.New("navigation volume needs a valid area and at least one bound tile")
	}
	for i := range volume.Min {
		if !finite(volume.Min[i]) || !finite(volume.Max[i]) || volume.Min[i] > volume.Max[i] {
			return nil, errors.New("navigation volume bounds must be finite and ordered")
		}
	}
	wanted := make(map[string]bool)
	var edits []DebugPolyEdit
	for _, bound := range volume.Tiles {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !debugTileBinding(bound.File, bound.Hash) || wanted[bound.File] {
			return nil, errors.New("navigation volume needs distinct hash-bound tile files")
		}
		wanted[bound.File] = true
		tileEdits, err := debugVolumeTileEdits(ctx, base, bound, volume)
		if err != nil {
			return nil, fmt.Errorf("paint navigation tile %s: %w", bound.File, err)
		}
		edits = append(edits, tileEdits...)
	}
	if len(edits) == 0 {
		return nil, errors.New("navigation volume contains no ground polygon centroid in its bound tiles")
	}
	return edits, nil
}

func debugVolumeTileEdits(ctx context.Context, base string, bound DebugVolumeTile, volume DebugVolume) ([]DebugPolyEdit, error) {
	source := filepath.Join(base, "mmaps", bound.File)
	info, err := os.Stat(source)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("bound navigation volume tile must be a regular file")
	}
	data, err := readBounded(source, 32<<20)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(fmt.Sprintf("%x", sha256.Sum256(data)), bound.Hash) {
		return nil, errors.New("navigation volume tile hash does not match the base")
	}
	body, err := tileBody(data)
	if err != nil {
		return nil, err
	}
	tile, err := debugDetourLayout(body)
	if err != nil {
		return nil, err
	}
	if tile.id != bound.Tile {
		return nil, errors.New("navigation volume tile identity does not match the base")
	}
	var edits []DebugPolyEdit
	for index := range tile.polygons {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		poly, err := tile.groundPolygon(index)
		if err != nil {
			return nil, err
		}
		if poly != nil && tile.inVolume(poly, volume) {
			edits = append(edits, DebugPolyEdit{Tile: bound.Tile, File: bound.File, Hash: bound.Hash, Index: index, Area: &volume.Area})
		}
	}
	return edits, nil
}

func (d debugDetourTile) inVolume(poly []byte, volume DebugVolume) bool {
	count := int(poly[30])
	var totals [3]float64
	for i := range count {
		vertex := int(binary.LittleEndian.Uint16(poly[4+i*2:]))
		at := debugDetourHeaderSize + vertex*debugDetourVertexSize
		// Detour stores WoW Y, Z, X.
		for axis, offset := range [3]int{8, 0, 4} {
			totals[axis] += float64(math.Float32frombits(binary.LittleEndian.Uint32(d.body[at+offset:])))
		}
	}
	for axis, total := range totals {
		center := total / float64(count)
		if !(center >= float64(volume.Min[axis]) && center <= float64(volume.Max[axis])) {
			return false
		}
	}
	return true
}
