package buddynav

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const (
	debugContextMaxRadius         = 65
	debugContextMaxSpawns         = 128
	debugContextMaxVertices       = 1_000_000
	debugContextMaxTriangleChecks = 1_000_000
	debugContextMaxModelTriangles = 8_000
	debugContextMaxTriangles      = 20_000
)

// InspectDebugContext extracts nearby VMAP collision surfaces in WoW world
// coordinates. It reads static collision assets and leaves navigation assets
// unchanged. A returned error with some triangles indicates partial coverage.
func InspectDebugContext(ctx context.Context, root string, mapID uint32, center Point, radius float32) ([][3][3]float32, error) {
	if root == "" || !clientMap(mapID) || !worldPoint(center) || !finite(radius) || radius <= 0 || radius > debugContextMaxRadius {
		return nil, errors.New("collision context requires a client asset directory, valid map and center, and radius in (0,65] yards")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir := filepath.Join(root, "vmaps")
	low := Point{center.X - radius, center.Y - radius, center.Z - 45}
	high := Point{center.X + radius, center.Y + radius, center.Z + 30}
	spawns, partial := readDebugContextSpawns(ctx, dir, mapID, low, high)
	if partial != nil && len(spawns) == 0 {
		return nil, partial
	}
	reader := newFloorReader(dir)
	reader.modelLimit = 16 << 20 // Match the bounded map planner's large WMO support.
	work := debugContextWork{vertices: debugContextMaxVertices, triangles: debugContextMaxTriangleChecks}
	seen := make(map[debugContextSpawnKey]struct{})
	internalLow := Point{vmapMid - high.X, vmapMid - high.Y, low.Z}
	internalHigh := Point{vmapMid - low.X, vmapMid - low.Y, high.Z}
	var result [][3][3]float32
	for i, spawn := range spawns {
		if i%64 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		if !debugContextBoxesOverlap(internalLow, internalHigh, spawn.lo, spawn.hi) {
			continue
		}
		key := debugContextSpawnKey{spawn.name, spawn.pos, spawn.scale, spawn.inv}
		if _, duplicate := seen[key]; duplicate {
			continue
		}
		if len(seen) >= debugContextMaxSpawns {
			return result, errors.New("collision context exceeds the spawn budget")
		}
		seen[key] = struct{}{}
		model, err := reader.model(spawn.name)
		if err != nil {
			partial = errors.Join(partial, fmt.Errorf("collision context model %q: %w", spawn.name, err))
			continue
		}
		result, err = appendDebugContextModel(ctx, result, spawn, model, low, high, &work)
		if err != nil {
			return result, fmt.Errorf("collision context model %q: %w", spawn.name, err)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return result, partial
}

type debugContextSpawnKey struct {
	name string
	pos  Point
	size float32
	inv  [3][3]float32
}

type debugContextWork struct {
	vertices  int
	triangles int
}

func readDebugContextSpawns(ctx context.Context, dir string, mapID uint32, low, high Point) ([]floorSpawn, error) {
	spawns, tiled, err := readGlobalFloorSpawns(dir, mapID)
	if err != nil {
		return nil, fmt.Errorf("collision context map tree: %w", err)
	}
	if !tiled {
		return spawns, nil
	}
	// WoW coordinates decrease as the asset grid index increases.
	firstX, firstY := mapGrid(high)
	lastX, lastY := mapGrid(low)
	loaded := false
	var partial error
	for x := max(firstX, 0); x <= min(lastX, 63); x++ {
		for y := max(firstY, 0); y <= min(lastY, 63); y++ {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			name := fmt.Sprintf("%03d_%02d_%02d.vmtile", mapID, y, x)
			data, err := readBounded(filepath.Join(dir, name), 2<<20)
			if errors.Is(err, os.ErrNotExist) {
				partial = errors.Join(partial, fmt.Errorf("collision context tile %s is missing", name))
				continue
			}
			if err != nil {
				partial = errors.Join(partial, fmt.Errorf("collision context tile %s: %w", name, err))
				continue
			}
			tile, err := parseFloorSpawns(data)
			if err != nil {
				partial = errors.Join(partial, fmt.Errorf("collision context tile %s: %w", name, err))
				continue
			}
			spawns = append(spawns, tile...)
			loaded = true
		}
	}
	if !loaded {
		return nil, errors.New("collision context has no installed spawn tiles in this window")
	}
	return spawns, partial
}

func appendDebugContextModel(ctx context.Context, out [][3][3]float32, spawn floorSpawn, model *floorModel, low, high Point, work *debugContextWork) ([][3][3]float32, error) {
	start := len(out)
	// The floor reader stores the inverse of an orthogonal rotation. Transpose
	// it to carry model vertices back to the collision map's axes.
	var forward [3][3]float32
	for row := range forward {
		for col := range forward[row] {
			forward[row][col] = spawn.inv[col][row]
		}
	}
	for _, group := range model.groups {
		if len(group.triangles) == 0 {
			continue
		}
		if len(group.vertices) > work.vertices {
			return out, errors.New("collision context exceeds the vertex work budget")
		}
		work.vertices -= len(group.vertices)
		worldVertices := make([][3]float32, len(group.vertices))
		var groupLow, groupHigh Point
		for i, local := range group.vertices {
			if i%1024 == 0 {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
			}
			v := floorMul(forward, local)
			v = Point{vmapMid - (spawn.pos.X + v.X*spawn.scale), vmapMid - (spawn.pos.Y + v.Y*spawn.scale), spawn.pos.Z + v.Z*spawn.scale}
			if !finite(v.X) || !finite(v.Y) || !finite(v.Z) {
				return out, errors.New("invalid transformed collision context vertex")
			}
			worldVertices[i] = [3]float32{v.X, v.Y, v.Z}
			if i == 0 {
				groupLow, groupHigh = v, v
			} else {
				groupLow = Point{min(groupLow.X, v.X), min(groupLow.Y, v.Y), min(groupLow.Z, v.Z)}
				groupHigh = Point{max(groupHigh.X, v.X), max(groupHigh.Y, v.Y), max(groupHigh.Z, v.Z)}
			}
		}
		if !debugContextBoxesOverlap(low, high, groupLow, groupHigh) {
			continue
		}
		if len(group.triangles) > work.triangles {
			return out, errors.New("collision context exceeds the triangle work budget")
		}
		work.triangles -= len(group.triangles)
		for i, index := range group.triangles {
			if i%1024 == 0 {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
			}
			a, b, c := worldVertices[index[0]], worldVertices[index[1]], worldVertices[index[2]]
			triangleLow := Point{min(a[0], b[0], c[0]), min(a[1], b[1], c[1]), min(a[2], b[2], c[2])}
			triangleHigh := Point{max(a[0], b[0], c[0]), max(a[1], b[1], c[1]), max(a[2], b[2], c[2])}
			if !debugContextBoxesOverlap(low, high, triangleLow, triangleHigh) {
				continue
			}
			if len(out)-start >= debugContextMaxModelTriangles || len(out) >= debugContextMaxTriangles {
				return out, errors.New("collision context exceeds the output triangle budget")
			}
			out = append(out, [3][3]float32{a, b, c})
		}
	}
	return out, nil
}

func debugContextBoxesOverlap(aLow, aHigh, bLow, bHigh Point) bool {
	return aLow.X <= bHigh.X && aHigh.X >= bLow.X &&
		aLow.Y <= bHigh.Y && aHigh.Y >= bLow.Y &&
		aLow.Z <= bHigh.Z && aHigh.Z >= bLow.Z
}
