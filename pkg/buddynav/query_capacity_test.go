package buddynav

import (
	"context"
	"errors"
	"testing"

	"github.com/o0olele/detour-go/detour"
)

func TestCorridorCapacityUsesFilteredGraphStatesAndLibraryBounds(t *testing.T) {
	p := testMesh(t)
	// Two filtered polygons and no cross-tile states: the dependency still
	// requires four nodes to create its first hash bucket.
	n, err := corridorNodeCapacity(context.Background(), p.mesh, p.filter)
	if err != nil || n != 4 {
		t.Fatal(n, err)
	}
	tile := p.mesh.GetTile(0)
	base := p.mesh.GetPolyRefBase(tile)
	for i := range tile.Polys {
		if i < int(tile.Header.PolyCount) {
			p.mesh.SetPolyFlags(base|detour.DtPolyRef(i), 1)
		}
	}
	// Distinct incoming sides create distinct node states; duplicate links do
	// not. These are the exact keys FindPath passes to GetNode.
	tile.Polys[0].FirstLink = 0
	tile.Polys[1].FirstLink = detour.DT_NULL_LINK
	tile.Polys[2].FirstLink = detour.DT_NULL_LINK
	tile.Links = []detour.DtLink{{Ref: base | 1, Side: 2, Next: 1}, {Ref: base | 1, Side: 2, Next: 2}, {Ref: base | 1, Side: 4, Next: detour.DT_NULL_LINK}}
	n, err = corridorNodeCapacity(context.Background(), p.mesh, p.filter)
	if err != nil || n != 5 {
		t.Fatal("unique state census", n, err)
	}
	p.mesh.SetPolyFlags(base|1, 8)
	n, err = corridorNodeCapacity(context.Background(), p.mesh, p.filter)
	if err != nil || n != 4 {
		t.Fatal("filtered target counted", n, err)
	}
	// The library actually accepts its uint16 maximum and refuses one more.
	q := detour.DtAllocNavMeshQuery()
	if st := q.Init(p.mesh, int(detour.DT_NULL_IDX)); detour.DtStatusFailed(st) {
		t.Fatal(st)
	}
	if st := q.Init(p.mesh, int(detour.DT_NULL_IDX)+1); !detour.DtStatusFailed(st) {
		t.Fatal("index overflow accepted", st)
	}
}

func TestCorridorCapacityRejectsMalformedGraphAndCancellation(t *testing.T) {
	for _, mode := range []string{"cycle", "index", "side", "polygons", "canceled"} {
		t.Run(mode, func(t *testing.T) {
			p := testMesh(t)
			tile := p.mesh.GetTile(0)
			base := p.mesh.GetPolyRefBase(tile)
			tile.Polys[0].FirstLink = 0
			tile.Links = []detour.DtLink{{Ref: base, Side: 0xff, Next: detour.DT_NULL_LINK}}
			ctx := context.Background()
			switch mode {
			case "cycle":
				tile.Links[0].Next = 0
			case "index":
				tile.Links[0].Next = 10
			case "side":
				tile.Links[0].Side = 8
			case "polygons":
				tile.Header.PolyCount = int32(len(tile.Polys) + 1)
			case "canceled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			_, err := corridorNodeCapacity(ctx, p.mesh, p.filter)
			if err == nil {
				t.Fatal("invalid graph accepted")
			}
			if mode == "canceled" && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		})
	}
}
