package buddynav

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/o0olele/detour-go/detour"
)

func debugExtrusionPlanner(t *testing.T, dir, name string) *planner {
	t.Helper()
	mesh, err := loadMeshTiles(t.Context(), filepath.Join(dir, "mmaps"), 0, []string{name}, 0)
	if err != nil {
		t.Fatal(err)
	}
	q := detour.DtAllocNavMeshQuery()
	if st := q.Init(mesh, 4096); st != detour.DT_SUCCESS {
		t.Fatal(st)
	}
	filter := detour.DtAllocDtQueryFilter()
	filter.SetIncludeFlags(1)
	filter.SetExcludeFlags(^uint16(1))
	return &planner{mesh: mesh, query: q, filter: filter}
}

func debugExtrusionPath(t *testing.T, p *planner, a, b Point) []uint32 {
	t.Helper()
	start, _, err := p.groundRef(a)
	if err != nil {
		t.Fatal("start", a, err)
	}
	end, _, err := p.groundRef(b)
	if err != nil {
		t.Fatal("end", b, err)
	}
	from, to := recast(a), recast(b)
	var path [256]detour.DtPolyRef
	var n int
	if st := p.query.FindPath(start, end, from[:], to[:], p.filter, path[:], &n, len(path)); st != detour.DT_SUCCESS || n == 0 || path[n-1] != end {
		t.Fatalf("incomplete Detour path %x, count %d", st, n)
	}
	result := make([]uint32, n)
	for i, ref := range path[:n] {
		result[i] = p.mesh.DecodePolyIdPoly(ref)
	}
	return result
}

func TestDebugExtrusionCopiedDockPath(t *testing.T) {
	assets := os.Getenv("BUDDY_NAV_SURFACE_TEST_DATA_DIR")
	if assets == "" {
		t.Skip("set BUDDY_NAV_SURFACE_TEST_DATA_DIR to copied public dock navigation")
	}
	const name = "0003933.mmtile"
	const hash = "60fcfcd759a4938ca62e5183c40a12f2335256e5ed9b7283d9bfb64d39108641"
	e := DebugExtrudeEdit{Tile: "11/22/0", File: name, Hash: hash, Index: 2182, Detail: 3, Edge: 0, Vertices: [2][3]float32{{-3926.004150390625, -621.1354370117188, 5.2923736572265625}, {-3924.404052734375, -624.33544921875, 5.2923736572265625}}}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "mmaps"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, collection := range []string{"maps", "vmaps"} {
		if err := os.Symlink(filepath.Join(assets, collection), filepath.Join(dir, collection)); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{name, "000.mmap"} {
		data, err := os.ReadFile(filepath.Join(assets, "mmaps", file))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "mmaps", file), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	start, goal := Point{-3925.4214, -621.6484, 5.2923737}, Point{-3897.7754, -606.0532, 5.288626}
	before := debugExtrusionPlanner(t, dir, name)
	if ref, _, err := before.groundRef(start); err == nil {
		t.Fatalf("baseline has ground over new dock start: %d", ref)
	}
	oldGoal, oldHeight, err := before.groundRef(goal)
	if err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(t.TempDir(), "version")
	apply, err := ApplyDebugRevision(t.Context(), dir, output, "dock", DebugRevision{AssetID: "dock", Extrusions: []DebugExtrudeEdit{e}})
	if err != nil {
		t.Fatal(err)
	}
	if len(apply.Files) != 1 || apply.Files[0].OriginalHash != hash {
		t.Fatal(apply.Files)
	}
	rawTile := func(root string) *detour.DtMeshTile {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(root, "mmaps", name))
		if err != nil {
			t.Fatal(err)
		}
		body, err := tileBody(data)
		if err != nil {
			t.Fatal(err)
		}
		tile, err := debugReadExtrusionMesh(body)
		if err != nil {
			t.Fatal(err)
		}
		return tile
	}
	src, edited := rawTile(dir), rawTile(output)
	if !slices.Equal(src.Verts, edited.Verts[:len(src.Verts)]) || !slices.Equal(src.DetailVerts, edited.DetailVerts[:len(src.DetailVerts)]) ||
		!slices.Equal(src.DetailTris, edited.DetailTris[:len(src.DetailTris)]) || !slices.Equal(src.DetailMeshes, edited.DetailMeshes[:len(src.DetailMeshes)]) {
		t.Fatal("existing dock surface changed")
	}
	for i, poly := range src.Polys {
		// Detour initializes FirstLink for the newly allocated link table on load.
		poly.FirstLink = edited.Polys[i].FirstLink
		if i == e.Index {
			poly.Neis[e.Edge] = uint16(src.Header.OffMeshBase + 1)
		}
		if poly != edited.Polys[i] {
			t.Fatalf("original polygon %d changed beyond the edited edge: %+v vs %+v", i, poly, edited.Polys[i])
		}
	}
	changed := debugExtrusionPlanner(t, output, name)
	newGoal, newHeight, err := changed.groundRef(goal)
	if err != nil || oldGoal != newGoal || oldHeight != newHeight {
		t.Fatalf("existing goal changed from %d/%g to %d/%g: %v", oldGoal, oldHeight, newGoal, newHeight, err)
	}
	corridor := debugExtrusionPath(t, changed, start, goal)
	if len(corridor) < 3 || corridor[0] != uint32(src.Header.OffMeshBase) || corridor[1] != uint32(e.Index) {
		t.Fatalf("did not traverse authored dock seam: %v", corridor)
	}
	parentSurface, err := debugDetailTriangles(src, e.Index, debugWorldCorners(src.Verts, &src.Polys[e.Index]))
	if err != nil {
		t.Fatal(err)
	}
	var originalStart Point
	for _, v := range parentSurface[e.Detail] {
		originalStart.X += v[0] / 3
		originalStart.Y += v[1] / 3
		originalStart.Z += v[2] / 3
	}
	if originalPath, editedPath := debugExtrusionPath(t, before, originalStart, goal), debugExtrusionPath(t, changed, originalStart, goal); !slices.Equal(originalPath, editedPath) {
		t.Fatalf("old route changed: %v vs %v", originalPath, editedPath)
	}
	again := debugExtrusionPath(t, debugExtrusionPlanner(t, output, name), start, goal)
	if !slices.Equal(again, corridor) {
		t.Fatalf("reloaded route differs: %v", again)
	}
	if _, _, err := debugExtrusionPlanner(t, dir, name).groundRef(start); err == nil {
		t.Fatal("selecting original version retained authored polygon")
	}
	physicalStart := Point{start.X, start.Y, 5.1416316}
	if _, err := PlanMapContext(t.Context(), dir, 0, physicalStart, goal); err == nil {
		t.Fatal("baseline already planned from the original dock position")
	}
	walk, err := PlanMapContext(t.Context(), output, 0, physicalStart, goal)
	if err != nil || len(walk) < 2 {
		t.Fatalf("ordinary edited route: %v, %v", walk, err)
	}
	t.Logf("original %d ground polygons, edited %d, real A* strip %v, %d physical route samples, edited file %s", src.Header.OffMeshBase, edited.Header.OffMeshBase, corridor, len(walk), apply.Files[0].Hash)
}

func TestDebugExtrusionPreservesDetailPortalAndOffMesh(t *testing.T) {
	const edge = uint16(0xffff)
	p := detour.DtNavMeshCreateParams{
		Verts: []uint16{2, 10, 2, 2, 12, 6, 8, 12, 6, 8, 10, 2}, VertCount: 4, Polys: []uint16{0, 1, 2, 3, edge, edge, 0x8002, edge}, PolyCount: 1, Nvp: 4, PolyFlags: []uint16{1}, PolyAreas: []uint8{11},
		Bmin: [3]float32{0, 0, 0}, Bmax: [3]float32{8, 8, 8}, Cs: 1, Ch: .125, WalkableHeight: 2, WalkableRadius: .5, WalkableClimb: .5, BuildBvTree: true,
		DetailMeshes: []uint32{0, 5, 0, 3}, DetailVerts: []float32{2, 1.25, 2, 2, 1.5, 6, 8, 1.5, 6, 8, 1.25, 2, 2, 1.742, 4}, DetailVertsCount: 5, DetailTris: []byte{0, 4, 3, 17, 4, 1, 3, 1, 1, 2, 3, 5}, DetailTriCount: 3,
		// The second connection originates outside this tile. Detour stores only
		// the first record here, but reserves incoming link space for the second.
		OffMeshConCount: 2, OffMeshConVerts: []float32{3, 1.4, 3, 9, 1.4, 4, 9, 1.4, 5, 6, 1.4, 3}, OffMeshConRad: []float32{.6, .4}, OffMeshConFlags: []uint16{17, 1}, OffMeshConAreas: []uint8{9, 1}, OffMeshConDir: []uint8{1, 0}, OffMeshConUserID: []uint32{1234, 4321},
	}
	var body []byte
	var size int
	if !detour.DtCreateNavMeshData(&p, &body, &size) {
		t.Fatal("create fixture")
	}
	original := bytes.Clone(body)
	e := DebugExtrudeEdit{Tile: "0/0/0", File: "0003232.mmtile", Hash: fmt.Sprintf("%x", sha256.Sum256(body)), Index: 0, Detail: 0, Edge: 0, Vertices: [2][3]float32{{2.125, 1.123, 1.11}, {6.025, 1.234, 1.37}}}
	edited, err := debugExtrudeTile(t.Context(), body, e.Hash, []DebugExtrudeEdit{e})
	if err != nil {
		t.Fatal(err)
	}
	old, err := debugReadExtrusionMesh(body)
	if err != nil {
		t.Fatal(err)
	}
	next, err := debugReadExtrusionMesh(edited)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(body, original) || !slices.Equal(old.Verts[:12], next.Verts[:12]) || !slices.Equal(old.Verts[12:], next.Verts[18:]) ||
		!slices.Equal(old.DetailTris, next.DetailTris[:len(old.DetailTris)]) || !slices.Equal(old.DetailVerts, next.DetailVerts[:3]) {
		t.Fatal("existing base, detail or link coordinates changed")
	}
	if next.DetailMeshes[1].VertCount != 1 || !slices.Equal(next.DetailVerts[3:], old.DetailVerts) || next.Polys[1].GetArea() != 11 || next.Polys[1].Flags != 1 {
		t.Fatal("detail seam or inherited attributes lost")
	}
	oldLink := old.OffMeshCons[0]
	oldLink.Poly++
	if oldLink != next.OffMeshCons[0] || old.Polys[1].Flags != next.Polys[2].Flags || old.Polys[1].GetArea() != next.Polys[2].GetArea() || old.Polys[0].Neis[2] != next.Polys[0].Neis[2] || next.Header.MaxLinkCount != old.Header.MaxLinkCount+4 {
		t.Fatal("off-mesh connection or portal changed")
	}
	for _, tc := range []struct {
		name   string
		change func(*DebugExtrudeEdit)
	}{
		{"different_hash", func(x *DebugExtrudeEdit) { x.Hash = strings.Repeat("0", 64) }},
		{"different_layer", func(x *DebugExtrudeEdit) { x.Tile = "0/0/1" }},
		{"off_mesh_polygon", func(x *DebugExtrudeEdit) { x.Index = 1 }},
		{"wrong_detail", func(x *DebugExtrudeEdit) { x.Detail = 2 }},
		{"portal_edge", func(x *DebugExtrudeEdit) { x.Edge = 2 }},
		{"crossed_endpoints", func(x *DebugExtrudeEdit) { x.Vertices[0], x.Vertices[1] = x.Vertices[1], x.Vertices[0] }},
		{"inward", func(x *DebugExtrudeEdit) { x.Vertices[0][1] = 3; x.Vertices[1][1] = 3 }},
		{"outside_tile", func(x *DebugExtrudeEdit) { x.Vertices[0][1] = -1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invalid := e
			tc.change(&invalid)
			if _, err := debugExtrudeTile(t.Context(), body, e.Hash, []DebugExtrudeEdit{invalid}); err == nil {
				t.Fatal("accepted invalid pick")
			}
		})
	}
	if _, err := debugExtrudeTile(t.Context(), edited, e.Hash, []DebugExtrudeEdit{e}); err == nil {
		t.Fatal("accepted connected interior edge")
	}
	if _, err := debugExtrudeTile(t.Context(), body, e.Hash, []DebugExtrudeEdit{e, e}); err == nil {
		t.Fatal("duplicate extrusion on original edge")
	}
	for _, raw := range []string{`{"index":0,"edge":0,"vertices":[[1,2,3],[1,2,3]]}`, `{"index":0,"edge":0,"detail":0,"vertices":[[1,2,3,4],[1,2,3]]}`, `{"index":0,"edge":0,"detail":0,"vertices":[[1,null,3],[1,2,3]]}`} {
		if json.Unmarshal([]byte(raw), &DebugExtrudeEdit{}) == nil {
			t.Fatalf("accepted invalid edit %s", raw)
		}
	}
	if binary.LittleEndian.Uint32(edited[48:]) != 4 {
		t.Fatal("expected rebuilt BV tree for both ground polygons")
	}
}

// Two original unconnected faces: extruding toward the second must preserve
// both its floor clearance and its separate topology.
func TestDebugExtrusionGroundBindingAndIntersections(t *testing.T) {
	const boundary = uint16(0xffff)
	p := detour.DtNavMeshCreateParams{Verts: []uint16{2, 1, 2, 2, 1, 6, 6, 1, 6, 6, 1, 2, 0, 1, 2, 0, 1, 6, 1, 1, 6, 1, 1, 2}, VertCount: 8,
		Polys:     []uint16{0, 1, 2, 3, boundary, boundary, boundary, boundary, 4, 5, 6, 7, boundary, boundary, boundary, boundary},
		PolyCount: 2, Nvp: 4, PolyFlags: []uint16{1, 1}, PolyAreas: []uint8{1, 1}, Bmin: [3]float32{0, 0, 0}, Bmax: [3]float32{8, 8, 8},
		Cs: 1, Ch: 1, WalkableHeight: 2, WalkableClimb: .5, WalkableRadius: .5, BuildBvTree: true}
	dir := regionAssetDirectories(t)
	const name = "0003232.mmtile"
	run := func(outerY float32, paint *uint16) ([]byte, error) {
		t.Helper()
		var body []byte
		var size int
		if !detour.DtCreateNavMeshData(&p, &body, &size) {
			t.Fatal("could not build overlapping ground fixture")
		}
		raw := make([]byte, 56)
		for i, x := range []uint32{0x4d4d4150, 7, 20, uint32(size)} {
			binary.LittleEndian.PutUint32(raw[i*4:], x)
		}
		raw = append(raw, body...)
		hash := fmt.Sprintf("%x", sha256.Sum256(raw))
		if err := os.WriteFile(filepath.Join(dir, "mmaps", name), raw, 0600); err != nil {
			t.Fatal(err)
		}
		edit := DebugExtrudeEdit{Tile: "0/0/0", File: name, Hash: hash, Index: 0, Detail: 0, Edge: 0, Vertices: [2][3]float32{{2, outerY, 1}, {6, outerY, 1}}}
		revision := DebugRevision{AssetID: "separate", Extrusions: []DebugExtrudeEdit{edit}}
		if paint != nil {
			revision.Polygons = []DebugPolyEdit{{Tile: edit.Tile, File: edit.File, Hash: edit.Hash, Index: 0, Flags: paint}}
		}
		output := filepath.Join(t.TempDir(), "version")
		if _, err := ApplyDebugRevision(t.Context(), dir, output, revision.AssetID, revision); err != nil {
			if _, statErr := os.Lstat(output); !os.IsNotExist(statErr) {
				t.Fatal("rejected geometry left a version behind")
			}
			return nil, err
		}
		data, err := os.ReadFile(filepath.Join(output, "mmaps", name))
		if err != nil {
			t.Fatal(err)
		}
		return tileBody(data)
	}
	for _, outer := range []float32{.5, 1} {
		if _, err := run(outer, nil); err == nil || !strings.Contains(err.Error(), "intersects ground polygon 1") {
			t.Fatalf("same-floor intersection at %g: %v", outer, err)
		}
	}
	for i := 4; i < 8; i++ {
		p.Verts[3*i+1] = 5
	}
	masked := uint16(0)
	data, err := run(.5, &masked)
	if err != nil {
		t.Fatal("genuinely distinct layer or same-revision paint refused", err)
	}
	mesh, err := debugReadExtrusionMesh(data)
	if err != nil || mesh.Polys[0].Flags != 0 || mesh.Polys[2].Flags != 0 || mesh.Polys[1].Flags != 1 {
		t.Fatal("same-version mask not inherited", err)
	}
	p.PolyFlags[0] = 8
	dry := uint16(1)
	if _, err := run(.5, &dry); err == nil || !strings.Contains(err.Error(), "original dry NAV_GROUND") {
		t.Fatalf("paint made water into an extrusion source: %v", err)
	}
}
