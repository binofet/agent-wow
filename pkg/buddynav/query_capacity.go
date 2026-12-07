package buddynav

import (
	"context"
	"errors"

	"github.com/o0olele/detour-go/detour"
)

// A corridor search can visit a polygon separately through each tile side.
// Count those possible states in the already loaded, filtered graph rather
// than picking a node budget unrelated to that graph. Detour's hash chains use
// uint16 indices, with DT_NULL_IDX reserved; larger graphs can use that maximum
// but still must return a complete path. No partial result becomes authority.
func corridorNodeCapacity(ctx context.Context, mesh *detour.DtNavMesh, filter *detour.DtQueryFilter) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if mesh == nil || filter == nil {
		return 0, errors.New("corridor graph unavailable")
	}
	limit := int(detour.DT_NULL_IDX)
	states := make(map[detour.DtPolyRef]uint8)
	for i := 0; i < int(mesh.GetMaxTiles()); i++ {
		tile := mesh.GetTile(i)
		if tile == nil || tile.Header == nil {
			continue
		}
		if tile.Header.PolyCount < 0 || int(tile.Header.PolyCount) > len(tile.Polys) {
			return 0, errors.New("invalid corridor polygon bounds")
		}
		base := mesh.GetPolyRefBase(tile)
		for j := 0; j < int(tile.Header.PolyCount); j++ {
			if err := ctx.Err(); err != nil {
				return 0, err
			}
			ref := base | detour.DtPolyRef(j)
			if filter.PassFilter(ref, tile, &tile.Polys[j]) {
				states[ref] = 1 // Any selected start uses state0.
				if len(states) == limit {
					return limit, nil
				}
			}
		}
	}
	count := len(states)
	for i := 0; i < int(mesh.GetMaxTiles()); i++ {
		tile := mesh.GetTile(i)
		if tile == nil || tile.Header == nil {
			continue
		}
		base := mesh.GetPolyRefBase(tile)
		for j := 0; j < int(tile.Header.PolyCount); j++ {
			if _, included := states[base|detour.DtPolyRef(j)]; !included {
				continue
			}
			steps := 0
			for index := tile.Polys[j].FirstLink; index != detour.DT_NULL_LINK; index = tile.Links[index].Next {
				if err := ctx.Err(); err != nil {
					return 0, err
				}
				if uint64(index) >= uint64(len(tile.Links)) || steps >= len(tile.Links) {
					return 0, errors.New("invalid corridor link bounds or cycle")
				}
				steps++
				link := tile.Links[index]
				mask, included := states[link.Ref]
				if !included {
					continue
				}
				side := uint8(0)
				if link.Side != 0xff {
					if link.Side >= uint8(detour.DT_MAX_STATES_PER_NODE*2) {
						return 0, errors.New("unsupported corridor link side")
					}
					side = link.Side >> 1
				}
				bit := uint8(1) << side
				if mask&bit == 0 {
					states[link.Ref] = mask | bit
					count++
					if count == limit {
						return limit, nil
					}
				}
			}
		}
	}
	// Init divides maxNodes by4 to size its hash table. A smaller graph still
	// needs one bucket; this is a dependency precondition, not a route budget.
	return max(count, 4), nil
}
