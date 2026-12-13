package buddynav

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type corpusPoint struct {
	X, Y  float32
	Z     *float32
	ZHint *float32
}

type corpusCase struct {
	Name, Source, Remark string
	Start, Goal          corpusPoint
	VerifiedRouteRefused string
	Fallback             string
}

// Local check: CI has no client navigation data. Run with
//
//	BUDDY_NAV_DATA_DIR=/abs/dir/with/maps+mmaps+vmaps go test ./pkg/buddynav -run DireMaulWestRefusalCorpus -v
//
// Each recorded refusal is replayed at its map and coordinates and must
// produce a route. Where the report quotes a verification refusal, the strict
// verifier must still reproduce it, so the case keeps exercising the fallback.
func TestDireMaulWestRefusalCorpus(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "dmw_refusals.json"))
	if err != nil {
		t.Fatal(err)
	}
	var corpus struct {
		MapID uint32
		Cases []corpusCase
	}
	if err := json.Unmarshal(raw, &corpus); err != nil {
		t.Fatal(err)
	}
	if corpus.MapID != 429 || len(corpus.Cases) < 10 {
		t.Fatal("corpus lost cases", corpus.MapID, len(corpus.Cases))
	}
	for _, c := range corpus.Cases {
		if c.Name == "" || c.Source == "" || (c.Start.Z == nil) == (c.Start.ZHint == nil) || (c.Goal.Z == nil) == (c.Goal.ZHint == nil) {
			t.Fatal("each case needs a name, its source and exactly one of z/zHint per point:", c.Name)
		}
	}
	dir := os.Getenv("BUDDY_NAV_DATA_DIR")
	if dir == "" {
		t.Skip("BUDDY_NAV_DATA_DIR is not set: the Dire Maul West replay is a local check")
	}
	for _, child := range []string{"maps", "mmaps", "vmaps"} {
		if info, err := os.Stat(filepath.Join(dir, child)); err != nil || !info.IsDir() {
			t.Fatalf("BUDDY_NAV_DATA_DIR lacks %s", child)
		}
	}
	// A recorded XY without a height is placed on the navmesh floor nearest
	// its hint, searching a little around the rounded coordinate.
	resolve := func(t *testing.T, p corpusPoint, other corpusPoint) Point {
		t.Helper()
		if p.Z != nil {
			return Point{p.X, p.Y, *p.Z}
		}
		hint := *p.ZHint
		for _, d := range [][2]float32{{0, 0}, {1, 0}, {-1, 0}, {0, 1}, {0, -1}, {2, 2}, {-2, -2}, {2, -2}, {-2, 2}} {
			at := Point{p.X + d[0], p.Y + d[1], hint}
			layers, err := GroundLayersContext(context.Background(), dir, corpus.MapID, at, at)
			if err != nil || len(layers) == 0 {
				continue
			}
			best := layers[0]
			for _, h := range layers {
				if math.Abs(float64(h-hint)) < math.Abs(float64(best-hint)) {
					best = h
				}
			}
			at.Z = best
			return at
		}
		t.Fatalf("no navmesh floor within 3 yd of recorded point (%.1f,%.1f) near z=%.1f", p.X, p.Y, hint)
		return Point{}
	}
	for _, c := range corpus.Cases {
		t.Run(c.Name, func(t *testing.T) {
			start, goal := resolve(t, c.Start, c.Goal), resolve(t, c.Goal, c.Start)
			if c.VerifiedRouteRefused != "" {
				_, err := PlanLegContext(WithVerifiedRouteOnly(context.Background()), dir, corpus.MapID, start, goal)
				if err == nil || !strings.Contains(err.Error(), c.VerifiedRouteRefused) {
					t.Fatalf("strict verification no longer reproduces the recorded refusal %q: %v", c.VerifiedRouteRefused, err)
				}
			}
			report := &RouteReport{}
			path, err := PlanLegProgressContext(WithRouteReport(context.Background(), report), dir, corpus.MapID, start, goal)
			var partial *PartialGuidance
			if err != nil && !(len(path) >= 2 && asPartial(err, &partial)) {
				t.Fatalf("REFUSED again: %v\n  start=%+v goal=%+v\n  source: %s", err, start, goal, c.Source)
			}
			if len(path) < 2 || distance(path[0], start) > EndpointTolerance || distance(path[len(path)-1], start) < 1 {
				t.Fatalf("route makes no progress: %v", path)
			}
			for i := 1; i < len(path); i++ {
				if path[i-1].Z-path[i].Z > MaxUnverifiedDrop {
					t.Fatalf("route contains a fall at %+v", path[i-1])
				}
			}
			if c.Fallback != "" && !strings.Contains(strings.Join(report.Kinds(), ","), c.Fallback) {
				t.Fatalf("expected the %s fallback, got %v", c.Fallback, report.Fallbacks)
			}
			end := path[len(path)-1]
			t.Logf("route: %d points, ends %.1f yd from goal at (%.1f,%.1f,%.1f); fallbacks=%v; partial=%t",
				len(path), distance(end, goal), end.X, end.Y, end.Z, report.Fallbacks, partial != nil)
		})
	}
}

func asPartial(err error, target **PartialGuidance) bool {
	p, ok := err.(*PartialGuidance)
	*target = p
	return ok
}
