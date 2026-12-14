package buddynav

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"time"

	"github.com/o0olele/detour-go/detour"
)

// MeshLoadLimit bounds one cold load of a map window's navigation mesh. The
// load is not bounded by the caller's planning deadline: on a loaded host it
// can take longer than a 250 ms follow-planning attempt, and abandoning it
// meant every later attempt started from nothing, so follow stayed
// unavailable until one attempt happened to finish (Maribel: ~4 minutes).
// The caller still returns at its own deadline. The load continues and the
// next attempt for that window installs the finished mesh. A variable only
// so a test can shorten it.
var MeshLoadLimit = 30 * time.Second

// maxPendingMeshes bounds finished loads that no caller has collected yet,
// each up to maxMapMeshBytes of encoded mesh.
const maxPendingMeshes = 2

var errQueryInit = errors.New("initialize navigation query failed")

type meshLoad struct {
	done  chan struct{}
	mesh  *detour.DtNavMesh
	query *detour.DtNavMeshQuery
	err   error
}

// pendingMeshes holds loads in progress or finished and not yet collected.
// A load builds its own mesh and query from files; it touches no planner
// state, so it runs without the current-map planner gate.
var pendingMeshes = struct {
	sync.Mutex
	items map[mapPlannerKey]*meshLoad
	order []mapPlannerKey
}{items: make(map[mapPlannerKey]*meshLoad)}

// windowMesh returns the window's mesh and query, starting a load if none is
// in progress, and waits for it until ctx ends. A result is handed to one
// caller, which installs it in the planner cache; a failed load is reported
// once and the next call loads again.
func windowMesh(ctx context.Context, dir string, key mapPlannerKey) (*detour.DtNavMesh, *detour.DtNavMeshQuery, error) {
	pendingMeshes.Lock()
	load := pendingMeshes.items[key]
	if load == nil {
		load = &meshLoad{done: make(chan struct{})}
		for len(pendingMeshes.order) >= maxPendingMeshes {
			dropOldestPendingMesh()
		}
		pendingMeshes.items[key] = load
		pendingMeshes.order = append(pendingMeshes.order, key)
		go load.run(dir, key.window)
	}
	pendingMeshes.Unlock()
	select {
	case <-load.done:
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
	pendingMeshes.Lock()
	if pendingMeshes.items[key] == load {
		removePendingMesh(key)
	}
	pendingMeshes.Unlock()
	return load.mesh, load.query, load.err
}

func (l *meshLoad) run(dir string, w mapWindow) {
	defer close(l.done)
	defer func() {
		if recover() != nil {
			l.mesh, l.query, l.err = nil, nil, errors.New("invalid navigation mesh data")
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), MeshLoadLimit)
	defer cancel()
	mesh, err := loadMeshTiles(ctx, filepath.Join(dir, "mmaps"), w.mapID, w.meshTiles(), maxMapMeshBytes)
	if err != nil {
		l.err = err
		return
	}
	query := detour.DtAllocNavMeshQuery()
	if st := query.Init(mesh, 4096); detour.DtStatusFailed(st) {
		l.err = errQueryInit
		return
	}
	l.mesh, l.query = mesh, query
}

// Called with pendingMeshes held. A load still running finishes and is
// dropped; only its own goroutine refers to it.
func dropOldestPendingMesh() {
	removePendingMesh(pendingMeshes.order[0])
}

func removePendingMesh(key mapPlannerKey) {
	delete(pendingMeshes.items, key)
	for i, k := range pendingMeshes.order {
		if k == key {
			pendingMeshes.order = append(pendingMeshes.order[:i], pendingMeshes.order[i+1:]...)
			break
		}
	}
}
