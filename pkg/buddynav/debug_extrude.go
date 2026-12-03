package buddynav

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/o0olele/detour-go/detour"
)

// DebugExtrudeEdit extends the selected base edge A→B to two world-space
// endpoints A′, B′. Detail identifies the picked triangle on the original edge.
type DebugExtrudeEdit struct {
	Tile     string        `json:"tile"`
	File     string        `json:"file"`
	Hash     string        `json:"hash"`
	Index    int           `json:"index"`
	Detail   int           `json:"detail"`
	Edge     int           `json:"edge"`
	Vertices [2][3]float32 `json:"vertices"`
}

func (e *DebugExtrudeEdit) UnmarshalJSON(data []byte) error {
	var wire struct {
		Tile, File, Hash    string
		Index, Detail, Edge *int
		Vertices            [][]*float32
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	if wire.Index == nil || wire.Detail == nil || wire.Edge == nil || len(wire.Vertices) != 2 {
		return errors.New("extrusion needs an explicit polygon, detail triangle, base edge and two endpoints")
	}
	edit := DebugExtrudeEdit{Tile: wire.Tile, File: wire.File, Hash: wire.Hash, Index: *wire.Index, Detail: *wire.Detail, Edge: *wire.Edge}
	for i, v := range wire.Vertices {
		if len(v) != 3 {
			return errors.New("extrusion endpoints must be world XYZ triples")
		}
		for j, value := range v {
			if value == nil {
				return errors.New("extrusion coordinate is missing")
			}
			edit.Vertices[i][j] = *value
		}
	}
	*e = edit
	return nil
}

// Bind dry ground in the original file. An explicit area/flag paint in this
// revision then supplies the effective attributes inherited by the new strip.
func debugExtrusionGroundSources(body []byte, edits []DebugExtrudeEdit) error {
	if len(edits) == 0 {
		return nil
	}
	tile, err := debugDetourLayout(body)
	if err != nil {
		return err
	}
	for _, e := range edits {
		if e.Index < 0 || e.Index >= tile.polygons {
			return errors.New("extrusion polygon does not exist in the original tile")
		}
		poly, err := tile.groundPolygon(e.Index)
		if err != nil {
			return err
		}
		if poly == nil || binary.LittleEndian.Uint16(poly[28:]) != 1 {
			return errors.New("extrusion requires an original dry NAV_GROUND polygon")
		}
	}
	return nil
}

// Read the baked Detour 7 layout before invoking its native-layout builder.
// Tile links are runtime data. The BV tree is rebuilt from the detail surface.
func debugReadExtrusionMesh(data []byte) (*detour.DtMeshTile, error) {
	h := new(detour.DtMeshHeader)
	if _, err := binary.Decode(data, binary.LittleEndian, h); err != nil {
		return nil, err
	}
	if h.Magic != detour.DT_NAVMESH_MAGIC || h.Version != detour.DT_NAVMESH_VERSION ||
		h.OffMeshBase < 1 || h.OffMeshBase != h.DetailMeshCount || int64(h.OffMeshBase)+int64(h.OffMeshConCount) != int64(h.PolyCount) ||
		h.VertCount >= 1<<16 || h.PolyCount >= 1<<16 || int64(h.VertCount)-2*int64(h.OffMeshConCount) < 3 ||
		!finite(h.BvQuantFactor) || h.BvQuantFactor <= 0 {
		return nil, errors.New("inconsistent Detour extrusion tile header")
	}
	for _, v := range []float32{h.WalkableHeight, h.WalkableClimb, h.WalkableRadius} {
		if !finite(v) || v < 0 {
			return nil, errors.New("invalid Detour walkable dimensions")
		}
	}
	for axis := range h.Bmin {
		if !finite(h.Bmin[axis]) || !finite(h.Bmax[axis]) || h.Bmin[axis] > h.Bmax[axis] {
			return nil, errors.New("invalid Detour tile bounds")
		}
	}
	total := int64(debugDetourHeaderSize)
	for _, s := range [][2]int32{{h.VertCount, 12}, {h.PolyCount, 32}, {h.MaxLinkCount, 16}, {h.DetailMeshCount, 12}, {h.DetailVertCount, 12}, {h.DetailTriCount, 4}, {h.BvNodeCount, 16}, {h.OffMeshConCount, 36}} {
		if s[0] < 0 {
			return nil, errors.New("negative Detour tile count")
		}
		total += int64(s[0]) * int64(s[1])
	}
	if total != int64(len(data)) {
		return nil, errors.New("Detour tile sections do not match its length")
	}
	data = data[debugDetourHeaderSize:]
	take := func(n int) []byte { block := data[:n]; data = data[n:]; return block }
	t := &detour.DtMeshTile{Header: h, Verts: make([]float32, 3*int(h.VertCount)), Polys: make([]detour.DtPoly, h.PolyCount),
		DetailMeshes: make([]detour.DtPolyDetail, h.DetailMeshCount), DetailVerts: make([]float32, 3*int(h.DetailVertCount)), OffMeshCons: make([]detour.DtOffMeshConnection, h.OffMeshConCount)}
	// Section lengths and the fixed scalar widths above have already been checked.
	_, _ = binary.Decode(take(len(t.Verts)*4), binary.LittleEndian, t.Verts)
	_, _ = binary.Decode(take(len(t.Polys)*32), binary.LittleEndian, t.Polys)
	take(int(h.MaxLinkCount) * 16)
	for i := range t.DetailMeshes {
		row := take(12)
		t.DetailMeshes[i] = detour.DtPolyDetail{VertBase: binary.LittleEndian.Uint32(row), TriBase: binary.LittleEndian.Uint32(row[4:]), VertCount: row[8], TriCount: row[9]}
	}
	_, _ = binary.Decode(take(len(t.DetailVerts)*4), binary.LittleEndian, t.DetailVerts)
	t.DetailTris = slices.Clone(take(4 * int(h.DetailTriCount)))
	take(int(h.BvNodeCount) * 16)
	_, _ = binary.Decode(data, binary.LittleEndian, t.OffMeshCons)
	for _, coordinates := range [][]float32{t.Verts, t.DetailVerts} {
		for _, value := range coordinates {
			if !finite(value) {
				return nil, errors.New("nonfinite Detour vertex")
			}
		}
	}
	groundVerts := int(h.VertCount - 2*h.OffMeshConCount)
	for i, d := range t.DetailMeshes {
		p := &t.Polys[i]
		if p.GetType() != detour.DT_POLYTYPE_GROUND || p.VertCount < 3 || int(p.VertCount) > len(p.Verts) || d.TriCount == 0 ||
			uint64(d.VertBase)+uint64(d.VertCount) > uint64(h.DetailVertCount) || uint64(d.TriBase)+uint64(d.TriCount) > uint64(h.DetailTriCount) {
			return nil, fmt.Errorf("invalid Detour ground or detail polygon %d", i)
		}
		for _, v := range p.Verts[:p.VertCount] {
			if int(v) >= groundVerts {
				return nil, fmt.Errorf("invalid ground vertex on polygon %d", i)
			}
		}
		for j := 0; j < int(d.TriCount); j++ {
			at := 4 * (int(d.TriBase) + j)
			for _, v := range t.DetailTris[at : at+3] {
				if int(v) >= int(p.VertCount)+int(d.VertCount) {
					return nil, fmt.Errorf("invalid detail triangle on polygon %d", i)
				}
			}
		}
	}
	for i, c := range t.OffMeshCons {
		if int(c.Poly) != int(h.OffMeshBase)+i || t.Polys[c.Poly].GetType() != detour.DT_POLYTYPE_OFFMESH_CONNECTION {
			return nil, errors.New("unsupported off-mesh polygon layout")
		}
		if !finite(c.Rad) || c.Rad < 0 {
			return nil, errors.New("invalid off-mesh connection radius")
		}
		for _, v := range c.Pos {
			if !finite(v) {
				return nil, errors.New("invalid off-mesh connection coordinate")
			}
		}
	}
	return t, nil
}

func debugWorldCorners(verts []float32, p *detour.DtPoly) [][3]float32 {
	var corners [detour.DT_VERTS_PER_POLYGON][3]float32
	for i, v := range p.Verts[:p.VertCount] {
		at := 3 * int(v)
		corners[i] = [3]float32{verts[at+2], verts[at], verts[at+1]}
	}
	return corners[:p.VertCount]
}

func debugTurn(a, b, c [3]float32) float64 {
	return (float64(b[0])-float64(a[0]))*(float64(c[1])-float64(a[1])) - (float64(b[1])-float64(a[1]))*(float64(c[0])-float64(a[0]))
}

// Reject an intersection with any other face, except at either corner the
// new strip inherited from its parent. An additional coincident edge would
// require stitching that face too.
func debugExtrusionIntersects(a, b [][3]float32) bool {
	var tangentA, tangentB [3]float32
	var boundary float64
	touching := false
	for _, shape := range [][][3]float32{a, b} {
		for i, p := range shape {
			q := shape[(i+1)%len(shape)]
			if p[0] == q[0] && p[1] == q[1] {
				continue
			}
			loA, hiA := math.Inf(1), math.Inf(-1)
			loB, hiB := loA, hiA
			for _, v := range a {
				d := debugTurn(p, q, v)
				loA = min(loA, d)
				hiA = max(hiA, d)
			}
			for _, v := range b {
				d := debugTurn(p, q, v)
				loB = min(loB, d)
				hiB = max(hiB, d)
			}
			if hiA < loB || hiB < loA {
				return false
			}
			if hiA == loB || hiB == loA {
				touching = true
				tangentA, tangentB = p, q
				boundary = max(loA, loB)
			}
		}
	}
	if !touching {
		return true
	}
	// On a supporting line the convex intersection is a single interval.
	axis := 0
	if tangentA[0] == tangentB[0] {
		axis = 1
	}
	interval := func(shape [][3]float32) (float32, float32) {
		low, high := float32(math.Inf(1)), float32(math.Inf(-1))
		for _, v := range shape {
			if debugTurn(tangentA, tangentB, v) == boundary {
				low = min(low, v[axis])
				high = max(high, v[axis])
			}
		}
		return low, high
	}
	loA, hiA := interval(a)
	loB, hiB := interval(b)
	low, high := max(loA, loB), min(hiA, hiB)
	if low != high {
		return low < high
	}
	for _, parent := range a[:2] {
		if parent[axis] == low && debugTurn(tangentA, tangentB, parent) == boundary {
			return false
		}
	}
	return true
}

func debugExtrudeTile(ctx context.Context, data []byte, hash string, edits []DebugExtrudeEdit) ([]byte, error) {
	t, err := debugReadExtrusionMesh(data)
	if err != nil {
		return nil, err
	}
	h := t.Header
	if len(edits)+int(h.PolyCount) >= int(detour.DT_EXT_LINK) || 2*len(edits)+int(h.VertCount) >= math.MaxUint16 {
		return nil, errors.New("extrusions exceed Detour polygon or vertex index capacity")
	}
	tileID := fmt.Sprintf("%d/%d/%d", h.X, h.Y, h.Layer)
	ground := slices.Clone(t.Polys[:h.OffMeshBase])
	verts := slices.Clone(t.Verts[:3*(h.VertCount-2*h.OffMeshConCount)])
	for _, e := range edits {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if e.Tile != tileID || !strings.EqualFold(e.Hash, hash) || e.Index < 0 || e.Index >= int(h.OffMeshBase) {
			return nil, errors.New("extrusion tile, layer, original hash or ground polygon does not match")
		}
		p := &ground[e.Index]
		if e.Edge < 0 || e.Edge >= int(p.VertCount) || p.Neis[e.Edge] != 0 {
			return nil, errors.New("extrusion requires an unused ground boundary edge")
		}
		corners := debugWorldCorners(verts, p)
		surface, err := debugDetailTriangles(t, e.Index, corners)
		if err != nil {
			return nil, err
		}
		next := (e.Edge + 1) % len(corners)
		a, b := corners[e.Edge], corners[next]
		seam, err := debugExtrusionSeam(t, e, corners, surface)
		if err != nil {
			return nil, err
		}
		quad := [][3]float32{b, a, e.Vertices[0], e.Vertices[1]}
		// Interior lies on the same side of each edge of a convex source face.
		winding := 0.0
		for _, other := range corners {
			if turn := debugTurn(a, b, other); turn != 0 {
				winding = turn
				break
			}
		}
		for i, v := range quad {
			if !finite(v[0]) || !finite(v[1]) || !finite(v[2]) || v[0] <= h.Bmin[2] || v[0] >= h.Bmax[2] || v[1] <= h.Bmin[0] || v[1] >= h.Bmax[0] || v[2] < h.Bmin[1] || v[2] > h.Bmax[1] {
				return nil, errors.New("extrusion must stay within the selected tile's interior and height bounds")
			}
			if winding*debugTurn(v, quad[(i+1)%4], quad[(i+2)%4]) <= 0 {
				return nil, errors.New("extrusion must form a strictly convex outward strip in edge endpoint order")
			}
		}
		low, high := quad[0][2], quad[0][2]
		for _, v := range quad {
			low = min(low, v[2])
			high = max(high, v[2])
		}
		prev := b
		for _, v := range append(slices.Clone(seam), a) {
			if winding*debugTurn(e.Vertices[0], prev, v) <= 0 {
				return nil, errors.New("extrusion would fold across the original detail edge")
			}
			low = min(low, v[2])
			high = max(high, v[2])
			prev = v
		}
		for i := range ground {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if i == e.Index {
				continue
			}
			other := debugWorldCorners(verts, &ground[i])
			if !debugExtrusionIntersects(quad, other) {
				continue
			}
			minZ, maxZ := other[0][2], other[0][2]
			for _, v := range other {
				minZ = min(minZ, v[2])
				maxZ = max(maxZ, v[2])
			}
			d := t.DetailMeshes[i]
			for j := int(d.VertBase); j < int(d.VertBase)+int(d.VertCount); j++ {
				z := t.DetailVerts[3*j+1]
				minZ = min(minZ, z)
				maxZ = max(maxZ, z)
			}
			if minZ <= high+h.WalkableHeight && maxZ >= low-h.WalkableHeight {
				return nil, fmt.Errorf("extrusion intersects ground polygon %d on the selected layer", i)
			}
		}
		newPoly := detour.DtPoly{Flags: p.Flags, AreaAndtype: p.AreaAndtype, VertCount: 4}
		newPoly.Verts = [detour.DT_VERTS_PER_POLYGON]uint16{p.Verts[next], p.Verts[e.Edge], uint16(len(verts) / 3), uint16(len(verts)/3 + 1)}
		newPoly.Neis[0] = uint16(e.Index + 1)
		p.Neis[e.Edge] = uint16(len(ground) + 1)
		for _, v := range e.Vertices {
			verts = append(verts, v[1], v[2], v[0])
		}
		debugAppendStripDetail(t, seam)
		ground = append(ground, newPoly)
	}
	return debugBuildExtrusionMesh(t, ground, verts)
}

// Follow the marked detail boundary from base corner B back to A. A picked
// triangle on a nearby edge or an isolated collinear detail vertex cannot bind it.
func debugExtrusionSeam(t *detour.DtMeshTile, e DebugExtrudeEdit, corners [][3]float32, surface [][3][3]float32) ([][3]float32, error) {
	d := t.DetailMeshes[e.Index]
	a, b := uint8(e.Edge), uint8((e.Edge+1)%len(corners))
	type endpoint struct {
		index uint8
		pos   [3]float32
	}
	back := make(map[uint8]endpoint)
	picked := false
	for i, triangle := range surface {
		at := 4 * (int(d.TriBase) + i)
		indices := t.DetailTris[at : at+4]
		for j, v := range triangle {
			k := (j + 1) % 3
			if (indices[3]>>(2*j))&3 != 1 || !debugOnEdge(v, corners[a], corners[b]) || !debugOnEdge(triangle[k], corners[a], corners[b]) {
				continue
			}
			if _, exists := back[indices[k]]; exists {
				return nil, errors.New("ambiguous Detour detail edge")
			}
			back[indices[k]] = endpoint{indices[j], v}
			picked = picked || i == e.Detail
		}
	}
	if !picked {
		return nil, errors.New("picked detail triangle does not touch the selected boundary edge")
	}
	var seam [][3]float32
	for v := b; v != a; {
		next, ok := back[v]
		if !ok {
			return nil, errors.New("incomplete Detour detail edge")
		}
		delete(back, v)
		v = next.index
		if v != a {
			seam = append(seam, next.pos)
		}
	}
	if len(back) != 0 || len(seam)+4 > 256 {
		return nil, errors.New("invalid or unrepresentable Detour detail edge")
	}
	return seam, nil
}

// The fan from A′ follows every original sample, including independent heights.
func debugAppendStripDetail(t *detour.DtMeshTile, seam [][3]float32) {
	detail := detour.DtPolyDetail{VertBase: uint32(len(t.DetailVerts) / 3), TriBase: uint32(len(t.DetailTris) / 4), VertCount: uint8(len(seam)), TriCount: uint8(len(seam) + 2)}
	prev := byte(0)
	for i, v := range seam {
		t.DetailVerts = append(t.DetailVerts, v[1], v[2], v[0])
		next := byte(4 + i)
		t.DetailTris = append(t.DetailTris, 2, prev, next, 1<<2)
		prev = next
	}
	t.DetailTris = append(t.DetailTris, 2, prev, 1, 1<<2|1<<4, 2, 3, 0, 1|1<<2)
	t.DetailMeshes = append(t.DetailMeshes, detail)
}

// Convert baked neighbour codes into the Recast polygon input convention.
func debugBuilderNeighbor(nei uint16, groundCount int) (uint16, error) {
	switch nei {
	case 0:
		return math.MaxUint16, nil
	case detour.DT_EXT_LINK | 4:
		return 0x8000, nil
	case detour.DT_EXT_LINK | 2:
		return 0x8001, nil
	case detour.DT_EXT_LINK | 0:
		return 0x8002, nil
	case detour.DT_EXT_LINK | 6:
		return 0x8003, nil
	}
	if nei&detour.DT_EXT_LINK != 0 || int(nei) > groundCount {
		return 0, errors.New("unsupported Detour neighbor reference")
	}
	return nei - 1, nil
}

func debugBuildExtrusionMesh(t *detour.DtMeshTile, ground []detour.DtPoly, verts []float32) ([]byte, error) {
	h := t.Header
	p := detour.DtNavMeshCreateParams{TileX: h.X, TileY: h.Y, TileLayer: h.Layer, UserId: h.UserId, Bmin: h.Bmin, Bmax: h.Bmax,
		WalkableHeight: h.WalkableHeight, WalkableRadius: h.WalkableRadius, WalkableClimb: h.WalkableClimb, Cs: 1 / h.BvQuantFactor, Ch: 1,
		Nvp: detour.DT_VERTS_PER_POLYGON, PolyCount: int32(len(ground)), VertCount: int32(len(verts) / 3), Verts: make([]uint16, len(verts)),
		DetailTris: t.DetailTris, DetailTriCount: int32(len(t.DetailTris) / 4), OffMeshConCount: h.OffMeshConCount, BuildBvTree: true}
	for i, poly := range ground {
		var input [2 * detour.DT_VERTS_PER_POLYGON]uint16
		for j := range input {
			input[j] = math.MaxUint16
		}
		d := t.DetailMeshes[i]
		p.DetailMeshes = append(p.DetailMeshes, uint32(len(p.DetailVerts)/3), uint32(poly.VertCount)+uint32(d.VertCount), d.TriBase, uint32(d.TriCount))
		for j, vi := range poly.Verts[:poly.VertCount] {
			var err error
			input[j] = vi
			input[len(poly.Verts)+j], err = debugBuilderNeighbor(poly.Neis[j], len(ground))
			if err != nil {
				return nil, err
			}
			p.DetailVerts = append(p.DetailVerts, verts[3*int(vi):3*int(vi)+3]...)
		}
		p.DetailVerts = append(p.DetailVerts, t.DetailVerts[3*int(d.VertBase):3*(int(d.VertBase)+int(d.VertCount))]...)
		p.Polys = append(p.Polys, input[:]...)
		p.PolyFlags = append(p.PolyFlags, poly.Flags)
		p.PolyAreas = append(p.PolyAreas, poly.GetArea())
	}
	p.DetailVertsCount = int32(len(p.DetailVerts) / 3)
	for _, c := range t.OffMeshCons {
		p.OffMeshConVerts = append(p.OffMeshConVerts, c.Pos[:]...)
		p.OffMeshConRad = append(p.OffMeshConRad, c.Rad)
		p.OffMeshConFlags = append(p.OffMeshConFlags, t.Polys[c.Poly].Flags)
		p.OffMeshConAreas = append(p.OffMeshConAreas, t.Polys[c.Poly].GetArea())
		p.OffMeshConDir = append(p.OffMeshConDir, c.Flags)
		p.OffMeshConUserID = append(p.OffMeshConUserID, c.UserId)
	}
	// The baked file does not record its vertical voxel size. The builder uses
	// full floating detail vertices for BV bounds and off-mesh classification.
	// Its temporary voxel-derived base array is replaced with those identical
	// floats before this data can reach a query. No original vertex is resnapped.
	var out []byte
	var size int
	if !detour.DtCreateNavMeshData(&p, &out, &size) || size != len(out) {
		return nil, errors.New("Detour could not rebuild the extruded tile")
	}
	var header detour.DtMeshHeader
	if _, err := binary.Decode(out, binary.LittleEndian, &header); err != nil || header.OffMeshConCount != h.OffMeshConCount || header.BvQuantFactor != h.BvQuantFactor {
		return nil, errors.New("Detour changed original off-mesh coverage or BV scale")
	}
	// Only outgoing off-mesh records are serialized. The original builder
	// may also have reserved link slots for incoming endpoints in other tiles.
	// Retain that reserve in the rebuilt link section alongside each new quad.
	linkSlots := h.MaxLinkCount + 4*(header.OffMeshBase-h.OffMeshBase)
	if extra := linkSlots - header.MaxLinkCount; extra > 0 {
		at := debugDetourHeaderSize + 12*int(header.VertCount) + 32*int(header.PolyCount)
		out = slices.Insert(out, at, make([]byte, 16*int(extra))...)
		binary.LittleEndian.PutUint32(out[32:], uint32(linkSlots))
	}
	if len(out)+56 > 32<<20 {
		return nil, errors.New("extrusion exceeds the navigation tile loader's byte capacity")
	}
	offset := len(out) - 36*len(t.OffMeshCons)
	for i, old := range t.OffMeshCons {
		old.Poly += uint16(header.OffMeshBase - h.OffMeshBase)
		var built detour.DtOffMeshConnection
		if _, err := binary.Decode(out[offset+i*36:], binary.LittleEndian, &built); err != nil || built != old {
			return nil, errors.New("Detour changed an original off-mesh connection")
		}
	}
	stored := out[debugDetourHeaderSize:]
	for _, part := range [][]float32{verts, t.Verts[3*(h.VertCount-2*h.OffMeshConCount):]} {
		for _, v := range part {
			binary.LittleEndian.PutUint32(stored, math.Float32bits(v))
			stored = stored[4:]
		}
	}
	return out, nil
}
