package buddynav

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"math"
	"path/filepath"
	"strconv"

	"github.com/o0olele/detour-go/detour"
)

// DebugCase contains observed feet and a destination in WoW world yards.
// The last actor is the destination for all preceding actors.
type DebugCase struct {
	MapID    uint32            `json:"mapId"`
	Actors   []DebugActorInput `json:"actors"`
	Pad      float32           `json:"padding"`
	Baseline *DebugBaseline    `json:"baseline,omitempty"`
}

// DebugBaseline identifies a recorded case. The probe artifact time does not
// imply a time for the underlying observations unless one was recorded.
type DebugBaseline struct {
	Source    string `json:"source"`
	Main      string `json:"main"`
	ProbeTime string `json:"probeTime"`
	FeetTime  string `json:"feetTime,omitempty"`
}

type DebugActorInput struct {
	Name string `json:"name"`
	Feet Point  `json:"feet"`
}

type DebugBounds struct {
	MinX float32 `json:"minX"`
	MinY float32 `json:"minY"`
	MaxX float32 `json:"maxX"`
	MaxY float32 `json:"maxY"`
}

type DebugTile struct {
	ID     string  `json:"id"`
	File   string  `json:"file"`
	Hash   string  `json:"hash"`
	X      int32   `json:"x"`
	Y      int32   `json:"y"`
	Layer  int32   `json:"layer"`
	Radius float32 `json:"radius"`
	Height float32 `json:"height"`
	Climb  float32 `json:"climb"`
}

type DebugPolygon struct {
	Ref      string              `json:"ref"`
	Tile     string              `json:"tile"`
	Index    int                 `json:"index"`
	Flags    uint16              `json:"flags"`
	Area     uint8               `json:"area"`
	Vertices [][3]float32        `json:"vertices"`
	Surface  [][3][3]float32     `json:"-"`
	Edges    []DebugBoundaryEdge `json:"-"`
}

type DebugActor struct {
	Name       string      `json:"name"`
	Feet       [3]float32  `json:"feet"`
	Projected  *[3]float32 `json:"projected,omitempty"`
	Ref        string      `json:"ref,omitempty"`
	Attached   string      `json:"attachedRef,omitempty"`
	Horizontal *float64    `json:"horizontal,omitempty"`
	Vertical   *float32    `json:"vertical,omitempty"`
	Refusal    string      `json:"refusal,omitempty"`
}

type DebugRoute struct {
	Name           string       `json:"name"`
	Status         string       `json:"status"`
	PlannerRefusal string       `json:"plannerRefusal,omitempty"`
	WindowNote     string       `json:"windowNote,omitempty"`
	Corridor       []string     `json:"corridor,omitempty"`
	Funnel         [][3]float32 `json:"funnel,omitempty"`
}

type DebugScene struct {
	MapID    uint32         `json:"mapId"`
	AssetID  string         `json:"assetId"`
	Bounds   DebugBounds    `json:"bounds"`
	Tiles    []DebugTile    `json:"tiles"`
	Polygons []DebugPolygon `json:"polygons"`
	Actors   []DebugActor   `json:"actors"`
	Routes   []DebugRoute   `json:"routes"`
	Baseline *DebugBaseline `json:"baseline,omitempty"`
	Variant  string         `json:"variant,omitempty"`
	Costs    []DebugCost    `json:"costs,omitempty"`
}

type DebugCost struct {
	Area uint8   `json:"area"`
	Cost float32 `json:"cost"`
}

// InspectDebugScene makes a disposable Detour query from the same bounded map
// window as the planner. Geometry and refs are from that query's installed
// tiles. It does not cache a mutated query or write into the source assets.
func InspectDebugScene(ctx context.Context, root string, sample DebugCase, costs []DebugCost) (DebugScene, error) {
	if len(sample.Actors) < 2 || len(sample.Actors) > 8 || !finite(sample.Pad) || sample.Pad < 0 || sample.Pad > 60 {
		return DebugScene{}, errors.New("navigation inspection requires 2 to 8 actors and at most 60 yards of padding")
	}
	if sample.Pad == 0 {
		sample.Pad = 10
	}
	from, to := sample.Actors[0].Feet, sample.Actors[len(sample.Actors)-1].Feet
	window, err := newMapWindow(sample.MapID, from, to)
	if err != nil {
		return DebugScene{}, err
	}
	bounds := DebugBounds{from.X, from.Y, from.X, from.Y}
	lowZ, highZ := from.Z, from.Z
	for _, actor := range sample.Actors {
		if actor.Name == "" || len(actor.Name) > 40 || !window.contains(actor.Feet) || distance(actor.Feet, to) > MaxRouteLength {
			return DebugScene{}, errors.New("inspection actor is outside the bounded client map window")
		}
		p := actor.Feet
		bounds.MinX, bounds.MinY = min(bounds.MinX, p.X), min(bounds.MinY, p.Y)
		bounds.MaxX, bounds.MaxY = max(bounds.MaxX, p.X), max(bounds.MaxY, p.Y)
		lowZ, highZ = min(lowZ, p.Z), max(highZ, p.Z)
	}
	bounds.MinX, bounds.MinY = bounds.MinX-sample.Pad, bounds.MinY-sample.Pad
	bounds.MaxX, bounds.MaxY = bounds.MaxX+sample.Pad, bounds.MaxY+sample.Pad
	dir, err := mapDataDirectory(root)
	if err != nil {
		return DebugScene{}, err
	}
	mmaps := filepath.Join(dir, "mmaps")
	source := debugTileSource{digest: sha256.New(), tiles: make(map[[3]int32]DebugTile)}
	mesh, err := loadMeshTilesWithSource(ctx, mmaps, sample.MapID, window.meshTiles(), maxMapMeshBytes, source.record)
	if err != nil {
		return DebugScene{}, err
	}
	query := detour.DtAllocNavMeshQuery()
	if detour.DtStatusFailed(query.Init(mesh, 4096)) {
		return DebugScene{}, errors.New("initialize diagnostic Detour query")
	}
	filter := detour.DtAllocDtQueryFilter()
	filter.SetIncludeFlags(1 | 8)
	filter.SetExcludeFlags(^uint16(1 | 8))
	for _, cost := range costs {
		if cost.Area >= 64 || !finite(cost.Cost) || cost.Cost < 1 || cost.Cost > 1000 {
			return DebugScene{}, errors.New("Detour preview cost must be in [1,1000] for area 0 through 63")
		}
		filter.SetAreaCost(int(cost.Area), cost.Cost)
	}
	p := &planner{mapID: sample.MapID, mesh: mesh, query: query, filter: filter}
	result := DebugScene{MapID: sample.MapID, Bounds: bounds, AssetID: hex.EncodeToString(source.digest.Sum(nil)), Baseline: sample.Baseline, Costs: costs}
	for _, input := range sample.Actors {
		result.Actors = append(result.Actors, p.debugActor(input))
	}
	wanted := make(map[string]bool)
	for i, actor := range result.Actors[:len(result.Actors)-1] {
		if err := ctx.Err(); err != nil {
			return DebugScene{}, err
		}
		route := p.debugRoute(actor, result.Actors[len(result.Actors)-1])
		pairWindow, err := newMapWindow(sample.MapID, sample.Actors[i].Feet, to)
		if err != nil {
			return DebugScene{}, err
		}
		if pairWindow != window {
			route.WindowNote = fmt.Sprintf("Projected preview uses window %d/%d; strict pair uses %d/%d", window.x, window.y, pairWindow.x, pairWindow.y)
		}
		if _, err := PlanMapContext(ctx, dir, sample.MapID, sample.Actors[i].Feet, to); err != nil {
			route.PlannerRefusal = err.Error()
		}
		for _, ref := range route.Corridor {
			wanted[ref] = true
		}
		result.Routes = append(result.Routes, route)
	}
	for _, actor := range result.Actors {
		wanted[actor.Ref] = true
		wanted[actor.Attached] = true
	}
	err = debugCollectSurfaces(ctx, mesh, source, &result, wanted, lowZ-4, highZ+4, false)
	return result, err
}

func debugCollectSurfaces(ctx context.Context, mesh *detour.DtNavMesh, source debugTileSource, result *DebugScene, wanted map[string]bool, lowZ, highZ float32, includeEdges bool) error {
	for i := 0; i < int(mesh.GetMaxTiles()); i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		tile := mesh.GetTile(i)
		if tile.Header == nil {
			continue
		}
		h := tile.Header
		id := [3]int32{h.X, h.Y, h.Layer}
		meta, ok := source.tiles[id]
		if !ok {
			return fmt.Errorf("loaded Detour tile %v has no source file", id)
		}
		meta.Radius, meta.Height, meta.Climb = h.WalkableRadius, h.WalkableHeight, h.WalkableClimb
		base := mesh.GetPolyRefBase(tile)
		seen := false
		for index := 0; index < int(h.PolyCount); index++ {
			poly := tile.Polys[index]
			if poly.GetType() != detour.DT_POLYTYPE_GROUND || poly.VertCount < 3 {
				continue
			}
			ref := strconv.FormatUint(uint64(base|detour.DtPolyRef(index)), 10)
			vertices := make([][3]float32, 0, poly.VertCount)
			for _, vert := range poly.Verts[:poly.VertCount] {
				o := 3 * int(vert)
				vertices = append(vertices, [3]float32{tile.Verts[o+2], tile.Verts[o], tile.Verts[o+1]})
			}
			if !wanted[ref] && !debugInBounds(vertices, result.Bounds, lowZ, highZ) {
				continue
			}
			if len(result.Polygons) >= 2500 {
				return errors.New("navigation inspection contains more than 2500 polygons; reduce the padding or endpoint span")
			}
			surface, err := debugDetailTriangles(tile, index, vertices)
			if err != nil {
				return fmt.Errorf("polygon %s: %w", ref, err)
			}
			seen = true
			entry := DebugPolygon{Ref: ref, Tile: meta.ID, Index: index, Flags: poly.Flags, Area: poly.GetArea(), Vertices: vertices, Surface: surface}
			if includeEdges {
				entry.Edges = debugBoundaryEdges(&poly, vertices, surface)
			}
			result.Polygons = append(result.Polygons, entry)
		}
		if seen {
			result.Tiles = append(result.Tiles, meta)
		}
	}
	return nil
}

// DebugBoundaryEdge names an unconnected base edge and the real detail
// triangles that touch it. Tile portal edges are excluded.
type DebugBoundaryEdge struct {
	Index   int   `json:"index"`
	Details []int `json:"details"`
}

// InspectDebugRegion returns the original detail surfaces around a camera
// position. Unlike the route inspector it does not run a route for every pan.
func InspectDebugRegion(ctx context.Context, root string, mapID uint32, center Point, radius float32) (DebugScene, error) {
	if !finite(radius) || radius <= 0 || radius > 65 {
		return DebugScene{}, errors.New("navigation region radius must be in (0,65] yards")
	}
	window, err := newMapWindow(mapID, center, center)
	if err != nil {
		return DebugScene{}, err
	}
	dir, err := mapDataDirectory(root)
	if err != nil {
		return DebugScene{}, err
	}
	source := debugTileSource{digest: sha256.New(), tiles: make(map[[3]int32]DebugTile)}
	mesh, err := loadMeshTilesWithSource(ctx, filepath.Join(dir, "mmaps"), mapID, window.meshTiles(), maxMapMeshBytes, source.record)
	if err != nil {
		return DebugScene{}, err
	}
	bounds := DebugBounds{center.X - radius, center.Y - radius, center.X + radius, center.Y + radius}
	result := DebugScene{MapID: mapID, Bounds: bounds, AssetID: hex.EncodeToString(source.digest.Sum(nil))}
	err = debugCollectSurfaces(ctx, mesh, source, &result, nil, center.Z-45, center.Z+30, true)
	return result, err
}

// The Detour detail index convention is the one used by DebugUtils: each
// triangle references the base polygon vertices first, then detail vertices.
// Retain source heights instead of triangulating the plan-view outline.
func debugDetailTriangles(tile *detour.DtMeshTile, index int, vertices [][3]float32) ([][3][3]float32, error) {
	if index >= len(tile.DetailMeshes) {
		return nil, errors.New("missing Detour detail mesh")
	}
	detail := tile.DetailMeshes[index]
	surface := make([][3][3]float32, 0, detail.TriCount)
	for i := 0; i < int(detail.TriCount); i++ {
		v := (int(detail.TriBase) + i) * 4
		if v+3 >= len(tile.DetailTris) {
			return nil, errors.New("Detour detail triangle index is outside the tile")
		}
		var triangle [3][3]float32
		for j, corner := range tile.DetailTris[v : v+3] {
			if int(corner) < len(vertices) {
				triangle[j] = vertices[corner]
				continue
			}
			detailIndex := int(corner) - len(vertices)
			o := 3 * (int(detail.VertBase) + detailIndex)
			if detailIndex >= int(detail.VertCount) || o+2 >= len(tile.DetailVerts) {
				return nil, errors.New("Detour detail vertex index is outside the tile")
			}
			triangle[j] = [3]float32{tile.DetailVerts[o+2], tile.DetailVerts[o], tile.DetailVerts[o+1]}
		}
		surface = append(surface, triangle)
	}
	return surface, nil
}

func debugBoundaryEdges(poly *detour.DtPoly, vertices [][3]float32, surface [][3][3]float32) []DebugBoundaryEdge {
	var edges []DebugBoundaryEdge
	for i, a := range vertices {
		if poly.Neis[i] != 0 {
			continue
		}
		b := vertices[(i+1)%len(vertices)]
		rule := DebugBoundaryEdge{Index: i}
		for j, triangle := range surface {
			if (debugOnEdge(triangle[0], a, b) && debugOnEdge(triangle[1], a, b)) ||
				(debugOnEdge(triangle[1], a, b) && debugOnEdge(triangle[2], a, b)) ||
				(debugOnEdge(triangle[2], a, b) && debugOnEdge(triangle[0], a, b)) {
				rule.Details = append(rule.Details, j)
			}
		}
		if len(rule.Details) != 0 {
			edges = append(edges, rule)
		}
	}
	return edges
}

func debugOnEdge(p, a, b [3]float32) bool {
	dx, dy := float64(b[0]-a[0]), float64(b[1]-a[1])
	x, y := float64(p[0]-a[0]), float64(p[1]-a[1])
	length := math.Hypot(dx, dy)
	if length == 0 {
		return false
	}
	along := (x*dx + y*dy) / length
	return along >= -0.01 && along <= length+0.01 && math.Abs(x*dy-y*dx)/length <= 0.01
}

type debugTileSource struct {
	digest hash.Hash
	tiles  map[[3]int32]DebugTile
}

func (s debugTileSource) record(name string, data []byte) error {
	if filepath.Ext(name) == ".mmap" {
		_, _ = s.digest.Write(data)
		return nil
	}
	body, err := tileBody(data)
	if err != nil {
		return err
	}
	key := [3]int32{int32(binary.LittleEndian.Uint32(body[8:])), int32(binary.LittleEndian.Uint32(body[12:])), int32(binary.LittleEndian.Uint32(body[16:]))}
	if _, duplicate := s.tiles[key]; duplicate {
		return errors.New("two navigation files claim the same Detour tile")
	}
	sum := sha256.Sum256(data)
	_, _ = s.digest.Write([]byte(name))
	_, _ = s.digest.Write(sum[:])
	x, y, layer := key[0], key[1], key[2]
	s.tiles[key] = DebugTile{ID: fmt.Sprintf("%d/%d/%d", x, y, layer), File: name, Hash: hex.EncodeToString(sum[:]), X: x, Y: y, Layer: layer}
	return nil
}

func debugInBounds(vertices [][3]float32, b DebugBounds, lowZ, highZ float32) bool {
	lo, hi := vertices[0], vertices[0]
	for _, v := range vertices[1:] {
		for i := range v {
			lo[i], hi[i] = min(lo[i], v[i]), max(hi[i], v[i])
		}
	}
	return lo[0] <= b.MaxX && hi[0] >= b.MinX && lo[1] <= b.MaxY && hi[1] >= b.MinY && lo[2] <= highZ && hi[2] >= lowZ
}

func (p *planner) debugActor(input DebugActorInput) DebugActor {
	v := input.Feet
	a := DebugActor{Name: input.Name, Feet: [3]float32{v.X, v.Y, v.Z}}
	if ref, _, err := p.groundRef(v); err != nil {
		a.Refusal = err.Error()
	} else {
		a.Attached = strconv.FormatUint(uint64(ref), 10)
	}
	rc, ext := recast(v), [3]float32{0.5, 2, 0.5}
	var ref detour.DtPolyRef
	var near [3]float32
	if s := p.query.FindNearestPoly(rc[:], ext[:], p.filter, &ref, near[:]); detour.DtStatusFailed(s) || ref == 0 {
		return a
	}
	a.Ref = strconv.FormatUint(uint64(ref), 10)
	a.Projected = &[3]float32{near[2], near[0], near[1]}
	a.Horizontal = new(math.Hypot(float64(near[2]-v.X), float64(near[0]-v.Y)))
	a.Vertical = new(near[1] - v.Z)
	return a
}

func (p *planner) debugRoute(a, b DebugActor) DebugRoute {
	r := DebugRoute{Name: a.Name}
	if a.Projected == nil || b.Projected == nil {
		r.Status = "No projected endpoint in the normal Detour query box"
		return r
	}
	s, _ := strconv.ParseUint(a.Ref, 10, 64)
	e, _ := strconv.ParseUint(b.Ref, 10, 64)
	start, end := detour.DtPolyRef(s), detour.DtPolyRef(e)
	x := [3]float32{a.Projected[1], a.Projected[2], a.Projected[0]}
	y := [3]float32{b.Projected[1], b.Projected[2], b.Projected[0]}
	var refs [512]detour.DtPolyRef
	var n int
	st := p.query.FindPath(start, end, x[:], y[:], p.filter, refs[:], &n, len(refs))
	if n < 0 || n > len(refs) {
		r.Status = "Projected A* returned an invalid corridor size"
		return r
	}
	for _, ref := range refs[:n] {
		r.Corridor = append(r.Corridor, strconv.FormatUint(uint64(ref), 10))
	}
	if st != detour.DT_SUCCESS || n == 0 || refs[n-1] != end {
		r.Status = fmt.Sprintf("Projected A* incomplete (Detour %08x)", st)
		return r
	}
	var positions [MaxPoints * 3]float32
	var flags [MaxPoints]detour.DtStraightPathFlags
	var crossings [MaxPoints]detour.DtPolyRef
	var count int
	st = p.query.FindStraightPath(x[:], y[:], refs[:], n, positions[:], flags[:], crossings[:], &count, MaxPoints, detour.DT_STRAIGHTPATH_ALL_CROSSINGS)
	if st != detour.DT_SUCCESS || count < 1 || count > MaxPoints || flags[count-1]&detour.DT_STRAIGHTPATH_END == 0 {
		r.Status = fmt.Sprintf("Projected A* reaches target, but funnel is incomplete (Detour %08x)", st)
		return r
	}
	for i := range count {
		if flags[i]&detour.DT_STRAIGHTPATH_OFFMESH_CONNECTION != 0 {
			r.Status = "Projected A* includes an off-mesh link; the ground planner will not traverse it"
			r.Funnel = nil
			return r
		}
		r.Funnel = append(r.Funnel, [3]float32{positions[i*3+2], positions[i*3], positions[i*3+1]})
	}
	r.Status = fmt.Sprintf("Projected A* reaches target through %d polygons", n)
	return r
}
