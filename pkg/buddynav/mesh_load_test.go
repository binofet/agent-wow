package buddynav

import (
	"context"
	"os"
	"testing"
	"time"
)

// A mesh load that outlasts the caller's deadline keeps running, and the next
// attempt receives that mesh instead of starting over.
func TestColdMeshLoadOutlivesTheCallersDeadline(t *testing.T) {
	root := os.Getenv("BUDDY_NAV_MAP_TEST_DATA_DIR")
	if root == "" {
		t.Skip("set independently copied static client map assets")
	}
	dir, err := mapDataDirectory(root)
	if err != nil {
		t.Fatal(err)
	}
	w, err := newMapWindow(0, Point{-9900, -300, 0}, Point{-9870, -300, 0})
	if err != nil {
		t.Fatal(err)
	}
	key := mapPlannerKey{directory: dir, window: w}
	expired, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := windowMesh(expired, dir, key); err != context.Canceled {
		t.Fatal("an expired caller must return at once:", err)
	}
	pendingMeshes.Lock()
	load := pendingMeshes.items[key]
	pendingMeshes.Unlock()
	if load == nil {
		t.Fatal("the load must continue after its caller returned")
	}
	select {
	case <-load.done:
	case <-time.After(MeshLoadLimit):
		t.Fatal("load did not finish")
	}
	mesh, query, err := windowMesh(context.Background(), dir, key)
	if err != nil || mesh == nil || query == nil || mesh != load.mesh {
		t.Fatalf("the next attempt must receive the finished load: %v", err)
	}
	pendingMeshes.Lock()
	_, kept := pendingMeshes.items[key]
	pendingMeshes.Unlock()
	if kept {
		t.Fatal("a collected load must leave the pending set")
	}

	// Through the planner cache: a caller whose time ran out still installs
	// a mesh that is ready, so the attempt after it needs no load at all.
	other, err := newMapWindow(0, Point{-9550, -1200, 0}, Point{-9520, -1200, 0})
	if err != nil {
		t.Fatal(err)
	}
	otherKey := mapPlannerKey{directory: dir, window: other}
	if _, _, err := windowMesh(expired, dir, otherKey); err != context.Canceled {
		t.Fatal(err)
	}
	pendingMeshes.Lock()
	<-pendingMeshes.items[otherKey].done
	pendingMeshes.Unlock()
	<-currentMapPlanners.gate
	defer func() { currentMapPlanners.gate <- struct{}{} }()
	late, stop := context.WithCancel(context.Background())
	stop()
	if _, err := cachedMapPlanner(late, dir, other); err != context.Canceled {
		t.Fatal(err)
	}
	if currentMapPlanners.items[otherKey] == nil {
		t.Fatal("a planner built for a late caller must stay cached")
	}
	if p, err := cachedMapPlanner(context.Background(), dir, other); err != nil || p != currentMapPlanners.items[otherKey] {
		t.Fatal(err)
	}
}

// A failed load is reported once and the next attempt loads again.
func TestFailedMeshLoadIsRetried(t *testing.T) {
	dir := t.TempDir()
	w, err := newMapWindow(0, Point{-9900, -300, 0}, Point{-9870, -300, 0})
	if err != nil {
		t.Fatal(err)
	}
	key := mapPlannerKey{directory: dir, window: w}
	for range 2 {
		if _, _, err := windowMesh(context.Background(), dir, key); err == nil {
			t.Fatal("missing mesh files must fail")
		}
		pendingMeshes.Lock()
		_, kept := pendingMeshes.items[key]
		pendingMeshes.Unlock()
		if kept {
			t.Fatal("a failed load must not be kept")
		}
	}
}
