package buddynav

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func debugEditFixture(t *testing.T) (string, DebugPolyEdit, []byte) {
	t.Helper()
	base := regionAssetDirectories(t)
	start := Point{1500, -4200, 50}
	mapFixture(t, base, 1, start)
	mapFixture(t, base, 0, start)
	x, y := mapGrid(start)
	name := fmt.Sprintf("001%02d%02d.mmtile", x, y)
	original, err := os.ReadFile(filepath.Join(base, "mmaps", name))
	if err != nil {
		t.Fatal(err)
	}
	flags, area := uint16(0), uint8(12)
	return base, DebugPolyEdit{Tile: "0/0/0", File: name, Hash: fmt.Sprintf("%x", sha256.Sum256(original)), Index: 0, Flags: &flags, Area: &area}, original
}

func TestApplyDebugRevisionMakesIndependentPlannerVersion(t *testing.T) {
	isolateMapCache(t)
	base, edit, original := debugEditFixture(t)
	output := filepath.Join(t.TempDir(), "version-one")
	start, goal := Point{1500, -4200, 50}, Point{1505, -4200, 50}
	if _, err := PlanMapContext(t.Context(), base, 1, start, goal); err != nil {
		t.Fatal("baseline route unavailable", err)
	}
	result, err := ApplyDebugRevision(t.Context(), base, output, "baseline", DebugRevision{
		AssetID: "baseline", Label: "Mask test polygon", Polygons: []DebugPolyEdit{edit},
		Costs: []DebugAreaCost{{Area: 12, Cost: 2}}, Volumes: []DebugVolume{{Area: 4}}, Links: []DebugLink{{Radius: 1}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.OutputDir != output || len(result.Files) != 1 || result.Files[0].OriginalHash != edit.Hash || result.Files[0].Edits != 1 ||
		result.Drafts != (DebugApplyDrafts{Costs: 1, Volumes: 1, Links: 1}) {
		t.Fatalf("version summary = %+v", result)
	}
	manifest, err := os.ReadFile(filepath.Join(output, "revision.json"))
	var manifestData struct {
		Revision DebugRevision `json:"revision"`
	}
	if err != nil || json.Unmarshal(manifest, &manifestData) != nil || manifestData.Revision.Label != "Mask test polygon" {
		t.Fatalf("missing navigation version manifest: %s (%v)", manifest, err)
	}
	changedPath := filepath.Join(output, "mmaps", edit.File)
	changed, err := os.ReadFile(changedPath)
	if err != nil || result.Files[0].Hash != fmt.Sprintf("%x", sha256.Sum256(changed)) {
		t.Fatal("changed tile or its SHA-256 unavailable", err)
	}
	info, err := os.Lstat(changedPath)
	if err != nil || !info.Mode().IsRegular() {
		t.Fatal("changed tile is not a private regular file", err)
	}
	want := bytes.Clone(original)
	poly := 56 + 100 + int(binary.LittleEndian.Uint32(want[56+28:]))*12
	binary.LittleEndian.PutUint16(want[poly+28:], 0)
	want[poly+31] = 12
	if !bytes.Equal(changed, want) {
		t.Fatal("navigation edit changed bytes other than the requested polygon flags and area")
	}
	for _, path := range []string{"maps", "vmaps", "mmaps/001.mmap", "mmaps/000" + strings.TrimPrefix(edit.File, "001")} {
		if target, err := os.Readlink(filepath.Join(output, path)); err != nil || target != filepath.Join(base, path) {
			t.Fatalf("unchanged asset %s does not refer to the base: %q, %v", path, target, err)
		}
	}
	if _, err := PlanMapContext(t.Context(), output, 1, start, goal); err == nil {
		t.Fatal("normal route planner accepted a route through the masked polygon")
	}
	if _, err := PlanMapContext(t.Context(), base, 1, start, goal); err != nil {
		t.Fatal("editing the version changed the original route", err)
	}
	if data, err := os.ReadFile(filepath.Join(base, "mmaps", edit.File)); err != nil || !bytes.Equal(data, original) {
		t.Fatal("editing the version changed the original file", err)
	}
}

func TestApplyDebugRevisionRejectsStaleAndConflictingEdits(t *testing.T) {
	base, edit, original := debugEditFixture(t)
	for _, tc := range []struct {
		name string
		form func(*DebugRevision)
	}{
		{"wrong asset", func(r *DebugRevision) { r.AssetID = "stale" }},
		{"wrong hash", func(r *DebugRevision) { r.Polygons[0].Hash = strings.Repeat("0", 64) }},
		{"wrong tile", func(r *DebugRevision) { r.Polygons[0].Tile = "1/0/0" }},
		{"wrong index", func(r *DebugRevision) { r.Polygons[0].Index = 1 }},
		{"wrong area", func(r *DebugRevision) { area := uint8(64); r.Polygons[0].Area = &area }},
		{"wrong cost", func(r *DebugRevision) { r.Costs = []DebugAreaCost{{Area: 8, Cost: .5}} }},
		{"missing tile", func(r *DebugRevision) { r.Polygons[0].File = "0010000.mmtile" }},
		{"path traversal", func(r *DebugRevision) { r.Polygons[0].File = "../" + edit.File }},
		{"duplicate", func(r *DebugRevision) { r.Polygons = append(r.Polygons, edit) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output := filepath.Join(t.TempDir(), "version")
			revision := DebugRevision{AssetID: "baseline", Polygons: []DebugPolyEdit{edit}}
			tc.form(&revision)
			if _, err := ApplyDebugRevision(t.Context(), base, output, "baseline", revision); err == nil {
				t.Fatal("invalid revision was accepted")
			}
			if _, err := os.Lstat(output); !os.IsNotExist(err) {
				t.Fatal("failed revision left an output directory", err)
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	output := filepath.Join(t.TempDir(), "cancelled")
	if _, err := ApplyDebugRevision(ctx, base, output, "baseline", DebugRevision{AssetID: "baseline"}); err != context.Canceled {
		t.Fatal("cancelled revision continued", err)
	}
	if _, err := os.Lstat(output); !os.IsNotExist(err) {
		t.Fatal("cancelled revision left an output directory", err)
	}
	if data, err := os.ReadFile(filepath.Join(base, "mmaps", edit.File)); err != nil || !bytes.Equal(data, original) {
		t.Fatal("invalid edits changed original tile", err)
	}
}

func TestApplyDebugRevisionProtectsBaseAndExistingPath(t *testing.T) {
	base, edit, _ := debugEditFixture(t)
	parent := t.TempDir()
	baseLink := filepath.Join(parent, "base-link")
	if err := os.Symlink(base, baseLink); err != nil {
		t.Fatal(err)
	}
	existing := filepath.Join(parent, "existing")
	if err := os.Mkdir(existing, 0700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(existing, "marker")
	if err := os.WriteFile(marker, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	physicalMaps := filepath.Join(parent, "physical-maps")
	if err := os.Rename(filepath.Join(base, "maps"), physicalMaps); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(physicalMaps, filepath.Join(base, "maps")); err != nil {
		t.Fatal(err)
	}
	for _, output := range []string{base, filepath.Join(base, "version"), filepath.Join(baseLink, "version"), filepath.Join(physicalMaps, "version"), existing} {
		if _, err := ApplyDebugRevision(t.Context(), base, output, "baseline", DebugRevision{AssetID: "baseline", Polygons: []DebugPolyEdit{edit}}); err == nil {
			t.Fatalf("unsafe output path accepted: %s", output)
		}
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "keep" {
		t.Fatal("existing directory changed", err)
	}
}

func TestApplyDebugRevisionPaintsHashBoundVolume(t *testing.T) {
	base, edit, original := debugEditFixture(t)
	volume := DebugVolume{
		Min: [3]float32{1504, -4196, 49}, Max: [3]float32{1506, -4194, 51}, Area: 14,
		Tiles: []DebugVolumeTile{{Tile: edit.Tile, File: edit.File, Hash: edit.Hash}},
	}
	painted, err := DebugVolumeAreaEdits(t.Context(), base, volume)
	if err != nil || len(painted) != 1 || painted[0].File != edit.File || painted[0].Hash != edit.Hash ||
		painted[0].Index != edit.Index || painted[0].Flags != nil || painted[0].Area == nil || *painted[0].Area != 14 {
		t.Fatalf("volume preview = %+v, %v", painted, err)
	}
	want := bytes.Clone(original)
	poly := 56 + 100 + int(binary.LittleEndian.Uint32(want[56+28:]))*12
	want[poly+31] = 14
	output := filepath.Join(t.TempDir(), "version")
	result, err := ApplyDebugRevision(t.Context(), base, output, "baseline", DebugRevision{AssetID: "baseline", Volumes: []DebugVolume{volume}})
	if err != nil || result.AppliedVolumes != 1 || result.Drafts.Volumes != 0 || len(result.Files) != 1 {
		t.Fatalf("volume application = %+v, %v", result, err)
	}
	if data, err := os.ReadFile(filepath.Join(output, "mmaps", edit.File)); err != nil || !bytes.Equal(data, want) {
		t.Fatal("volume must paint area only", err)
	}
	if data, err := os.ReadFile(filepath.Join(base, "mmaps", edit.File)); err != nil || !bytes.Equal(data, original) {
		t.Fatal("volume changed baseline", err)
	}

	last := volume
	last.Area = 15
	edit.Area = nil
	overlap := filepath.Join(t.TempDir(), "overlapping-volume-version")
	_, err = ApplyDebugRevision(t.Context(), base, overlap, "baseline", DebugRevision{
		AssetID: "baseline", Volumes: []DebugVolume{volume, last}, Polygons: []DebugPolyEdit{edit},
	})
	if err != nil {
		t.Fatal(err)
	}
	want[poly+31] = 15
	binary.LittleEndian.PutUint16(want[poly+28:], *edit.Flags)
	if data, err := os.ReadFile(filepath.Join(overlap, "mmaps", edit.File)); err != nil || !bytes.Equal(data, want) {
		t.Fatal("later volume or overlapping direct flag edit was lost", err)
	}

	for _, mutate := range []func(*DebugVolume){
		func(v *DebugVolume) { v.Tiles[0].Hash = strings.Repeat("0", 64) },
		func(v *DebugVolume) { v.Tiles[0].Tile = "0/1/0" },
		func(v *DebugVolume) { v.Min[0], v.Max[0] = 1, 2 },
	} {
		bad := volume
		bad.Tiles = append([]DebugVolumeTile(nil), volume.Tiles...)
		mutate(&bad)
		badOutput := filepath.Join(t.TempDir(), "invalid-version")
		if _, err := ApplyDebugRevision(t.Context(), base, badOutput, "baseline", DebugRevision{AssetID: "baseline", Volumes: []DebugVolume{bad}}); err == nil {
			t.Fatal("invalid or empty bound volume accepted")
		}
		if _, err := os.Lstat(badOutput); !os.IsNotExist(err) {
			t.Fatal("failed volume left an output directory", err)
		}
	}
}
