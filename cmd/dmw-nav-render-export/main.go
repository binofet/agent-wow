// Command dmw-nav-render-export writes the walkable navmesh, nearby VMAP
// collision triangles, floor heights and planned routes around a centre point
// for offline 3D rendering. It only reads client navigation assets.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/agent-wow/agent-wow/pkg/buddynav"
)

// routeInput is one requested route. A missing z is resolved from the navmesh
// floor nearest zHint (or the area centre height).
type routeInput struct {
	Name  string     `json:"name"`
	Kind  string     `json:"kind,omitempty"`
	Start inputPoint `json:"start"`
	Goal  inputPoint `json:"goal"`
}

type inputPoint struct {
	X     float32  `json:"x"`
	Y     float32  `json:"y"`
	Z     *float32 `json:"z,omitempty"`
	ZHint *float32 `json:"zHint,omitempty"`
}

type polygonOut struct {
	Ref       string          `json:"ref"`
	Tile      string          `json:"tile"`
	Area      uint8           `json:"area"`
	Flags     uint16          `json:"flags"`
	Vertices  [][3]float32    `json:"vertices"`
	Triangles [][3][3]float32 `json:"triangles"`
	// Boundary lists unconnected base edges (no neighbour polygon) as vertex
	// index pairs into Vertices. Tile portal edges are not boundaries.
	Boundary [][2]int `json:"boundary"`
	MinZ     float32  `json:"minZ"`
	MaxZ     float32  `json:"maxZ"`
}

type floorLevel struct {
	Z       float32 `json:"z"`
	Area    float64 `json:"area"`
	MinZ    float32 `json:"minZ"`
	MaxZ    float32 `json:"maxZ"`
	Members int     `json:"triangles"`
}

type plannedRoute struct {
	OK          bool             `json:"ok"`
	Error       string           `json:"error,omitempty"`
	Points      []buddynav.Point `json:"points,omitempty"`
	Fallbacks   []string         `json:"fallbacks,omitempty"`
	Refused     string           `json:"verificationRefused,omitempty"`
	GoalReached bool             `json:"goalReached"`
	Elapsed     float64          `json:"elapsedMs"`
}

type detourRoute struct {
	Status         string       `json:"status,omitempty"`
	PlannerRefusal string       `json:"plannerRefusal,omitempty"`
	Funnel         [][3]float32 `json:"funnel,omitempty"`
	Corridor       []string     `json:"corridor,omitempty"`
	StartRef       string       `json:"startRef,omitempty"`
	GoalRef        string       `json:"goalRef,omitempty"`
	StartRefusal   string       `json:"startRefusal,omitempty"`
	GoalRefusal    string       `json:"goalRefusal,omitempty"`
}

type routeOut struct {
	Name        string         `json:"name"`
	Kind        string         `json:"kind,omitempty"`
	Start       buddynav.Point `json:"start"`
	Goal        buddynav.Point `json:"goal"`
	StartLayers []float32      `json:"startLayers"`
	GoalLayers  []float32      `json:"goalLayers"`
	// Detour is the raw A* corridor and string-pulled funnel on the navmesh,
	// plus PlanMapContext's refusal for the same pair.
	Detour detourRoute `json:"detour"`
	// Leg is PlanLegContext, the runtime short-leg planner (as cmd/nav-plan),
	// with its reported fallbacks.
	Leg plannedRoute `json:"leg"`
	// Strict is the same planner with fallbacks disabled.
	Strict plannedRoute `json:"strict"`
}

type export struct {
	Name         string         `json:"name"`
	MapID        uint32         `json:"mapId"`
	Center       buddynav.Point `json:"center"`
	Radius       float32        `json:"radius"`
	AssetID      string         `json:"assetId"`
	DataDir      string         `json:"dataDir"`
	Generated    string         `json:"generated"`
	Tiles        []string       `json:"tiles"`
	CenterLayers []float32      `json:"centerLayers"`
	// FloorGrid is the route sampler's physical floor (terrain/VMAP) beside
	// the navmesh height on every layer of a regular grid.
	FloorGrid      []buddynav.DebugFloorSample `json:"floorGrid"`
	FloorGridStep  float32                     `json:"floorGridStep"`
	FloorGridError string                      `json:"floorGridError,omitempty"`
	Floors         []floorLevel                `json:"floors"`
	Polygons       []polygonOut                `json:"polygons"`
	Collision      [][3][3]float32             `json:"collision"`
	CollisionError string                      `json:"collisionError,omitempty"`
	Routes         []routeOut                  `json:"routes"`
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "dmw-nav-render-export:", err)
		os.Exit(1)
	}
}

func run() error {
	dataDir := flag.String("data-dir", "", "client navigation asset directory (maps, mmaps, vmaps)")
	mapID := flag.Uint("map", 429, "map id")
	centerArg := flag.String("center", "", "x,y,z centre")
	radius := flag.Float64("radius", 40, "half-width of the exported square in yards (<=65)")
	routesPath := flag.String("routes", "", "optional JSON array of {name,kind,start,goal} routes; z or zHint per point")
	outDir := flag.String("out", ".", "output directory")
	name := flag.String("name", "area", "area name (file prefix)")
	noCollision := flag.Bool("no-collision", false, "skip VMAP collision export")
	floorStep := flag.Float64("floor-step", 0.5, "physical-floor grid spacing in yards (0 to skip)")
	flag.Parse()
	if *dataDir == "" || *centerArg == "" {
		return errors.New("--data-dir and --center are required")
	}
	center, err := parsePoint(*centerArg)
	if err != nil {
		return err
	}
	ctx := context.Background()
	m := uint32(*mapID)
	out := export{Name: *name, MapID: m, Center: center, Radius: float32(*radius), DataDir: *dataDir, Generated: time.Now().UTC().Format(time.RFC3339)}

	scene, err := buddynav.InspectDebugRegion(ctx, *dataDir, m, center, float32(*radius))
	if err != nil {
		return fmt.Errorf("navmesh region: %w", err)
	}
	out.AssetID = scene.AssetID
	for _, t := range scene.Tiles {
		out.Tiles = append(out.Tiles, t.ID+" "+t.File)
	}
	for _, p := range scene.Polygons {
		po := polygonOut{Ref: p.Ref, Tile: p.Tile, Area: p.Area, Flags: p.Flags, Vertices: p.Vertices, Triangles: p.Surface, MinZ: float32(math.Inf(1)), MaxZ: float32(math.Inf(-1))}
		for _, e := range p.Edges {
			po.Boundary = append(po.Boundary, [2]int{e.Index, (e.Index + 1) % len(p.Vertices)})
		}
		for _, tri := range p.Surface {
			for _, v := range tri {
				po.MinZ, po.MaxZ = min(po.MinZ, v[2]), max(po.MaxZ, v[2])
			}
		}
		out.Polygons = append(out.Polygons, po)
	}
	out.Floors = floorLevels(out.Polygons)
	out.CenterLayers, _ = buddynav.GroundLayersContext(ctx, *dataDir, m, center, center)

	if *floorStep > 0 {
		began := time.Now()
		out.FloorGridStep = float32(*floorStep)
		grid, gerr := buddynav.DebugFloorGridContext(ctx, *dataDir, m, center, float32(*radius), float32(*floorStep))
		out.FloorGrid = grid
		if gerr != nil {
			out.FloorGridError = gerr.Error()
		}
		mismatch := 0
		for _, s := range grid {
			if s.Known && math.Abs(float64(s.Physical-s.Mesh)) > 0.3 {
				mismatch++
			}
		}
		fmt.Fprintf(os.Stderr, "floor grid: %d samples, %d with physical floor >0.3 yd off the navmesh, %s\n", len(grid), mismatch, time.Since(began).Round(time.Millisecond))
	}

	if !*noCollision {
		tris, cerr := buddynav.InspectDebugContext(ctx, *dataDir, m, center, float32(*radius))
		out.Collision = tris
		if cerr != nil {
			out.CollisionError = cerr.Error()
		}
	}

	if *routesPath != "" {
		raw, err := os.ReadFile(*routesPath)
		if err != nil {
			return err
		}
		var inputs []routeInput
		if err := json.Unmarshal(raw, &inputs); err != nil {
			return fmt.Errorf("routes: %w", err)
		}
		for _, in := range inputs {
			out.Routes = append(out.Routes, planRoute(ctx, *dataDir, m, center, in))
		}
	}

	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		return err
	}
	base := filepath.Join(*outDir, *name)
	data, err := json.Marshal(out)
	if err != nil {
		return err
	}
	if err := os.WriteFile(base+".json", data, 0o644); err != nil {
		return err
	}
	if err := writeNavOBJ(base+"-navmesh.obj", out); err != nil {
		return err
	}
	if len(out.Collision) > 0 {
		if err := writeTriOBJ(base+"-collision.obj", "collision", out.Collision); err != nil {
			return err
		}
	}
	fmt.Fprintf(os.Stderr, "%s: %d polygons, %d floor levels, %d collision triangles%s, %d routes\n", *name, len(out.Polygons), len(out.Floors), len(out.Collision), suffix(out.CollisionError), len(out.Routes))
	for _, r := range out.Routes {
		fmt.Fprintf(os.Stderr, "  route %q: detour=%q leg ok=%v %s | strict ok=%v %s\n", r.Name, r.Detour.Status, r.Leg.OK, r.Leg.Error, r.Strict.OK, r.Strict.Error)
	}
	return nil
}

func suffix(e string) string {
	if e == "" {
		return ""
	}
	if len(e) > 120 {
		e = e[:120]
	}
	return " (partial: " + e + ")"
}

func parsePoint(s string) (buddynav.Point, error) {
	parts := strings.Split(s, ",")
	if len(parts) != 3 {
		return buddynav.Point{}, errors.New("point must be x,y,z")
	}
	var v [3]float32
	for i, p := range parts {
		f, err := strconv.ParseFloat(strings.TrimSpace(p), 32)
		if err != nil {
			return buddynav.Point{}, err
		}
		v[i] = float32(f)
	}
	return buddynav.Point{X: v[0], Y: v[1], Z: v[2]}, nil
}

// resolve reports the navmesh floors at the point's XY and, when no exact z
// was given, uses the floor nearest zHint (or the area centre height).
func resolve(ctx context.Context, dir string, m uint32, center buddynav.Point, p inputPoint) (buddynav.Point, []float32) {
	want := center.Z
	if p.ZHint != nil {
		want = *p.ZHint
	}
	if p.Z != nil {
		want = *p.Z
	}
	q := buddynav.Point{X: p.X, Y: p.Y, Z: want}
	layers, _ := buddynav.GroundLayersContext(ctx, dir, m, q, q)
	if p.Z == nil && len(layers) > 0 {
		best := layers[0]
		for _, h := range layers {
			if math.Abs(float64(h-want)) < math.Abs(float64(best-want)) {
				best = h
			}
		}
		q.Z = best
	}
	return q, layers
}

func planRoute(ctx context.Context, dir string, m uint32, center buddynav.Point, in routeInput) routeOut {
	r := routeOut{Name: in.Name, Kind: in.Kind}
	r.Start, r.StartLayers = resolve(ctx, dir, m, center, in.Start)
	r.Goal, r.GoalLayers = resolve(ctx, dir, m, center, in.Goal)
	scene, err := buddynav.InspectDebugScene(ctx, dir, buddynav.DebugCase{MapID: m, Pad: 5, Actors: []buddynav.DebugActorInput{{Name: "start", Feet: r.Start}, {Name: "goal", Feet: r.Goal}}}, nil)
	if err != nil {
		r.Detour.Status = "inspection failed: " + err.Error()
	} else {
		if len(scene.Routes) > 0 {
			d := scene.Routes[0]
			r.Detour.Status, r.Detour.PlannerRefusal, r.Detour.Funnel, r.Detour.Corridor = d.Status, d.PlannerRefusal, d.Funnel, d.Corridor
			if r.Detour.Status == "" {
				r.Detour.Status = "complete"
			}
		}
		if len(scene.Actors) == 2 {
			r.Detour.StartRef, r.Detour.StartRefusal = scene.Actors[0].Ref, scene.Actors[0].Refusal
			r.Detour.GoalRef, r.Detour.GoalRefusal = scene.Actors[1].Ref, scene.Actors[1].Refusal
		}
	}
	r.Leg = plan(ctx, dir, m, r.Start, r.Goal)
	r.Strict = plan(buddynav.WithVerifiedRouteOnly(ctx), dir, m, r.Start, r.Goal)
	return r
}

func plan(ctx context.Context, dir string, m uint32, start, goal buddynav.Point) plannedRoute {
	report := &buddynav.RouteReport{}
	ctx = buddynav.WithRouteReport(ctx, report)
	began := time.Now()
	points, err := buddynav.PlanLegContext(ctx, dir, m, start, goal)
	res := plannedRoute{Elapsed: float64(time.Since(began).Microseconds()) / 1000, Points: points, Refused: report.Refused}
	if err != nil {
		res.Error = err.Error()
	} else {
		res.OK = true
	}
	for _, f := range report.Fallbacks {
		res.Fallbacks = append(res.Fallbacks, f.String())
	}
	if len(points) > 0 {
		e := points[len(points)-1]
		res.GoalReached = math.Hypot(float64(e.X-goal.X), float64(e.Y-goal.Y)) <= 2 && math.Abs(float64(e.Z-goal.Z)) <= 2
	}
	return res
}

// floorLevels clusters detail triangles by centroid height (gaps over 0.75 yd
// start a new level) and weights each level by its plan-view area.
func floorLevels(polys []polygonOut) []floorLevel {
	type sample struct {
		z    float32
		area float64
	}
	var samples []sample
	for _, p := range polys {
		for _, t := range p.Triangles {
			z := (t[0][2] + t[1][2] + t[2][2]) / 3
			a := math.Abs(float64((t[1][0]-t[0][0])*(t[2][1]-t[0][1])-(t[2][0]-t[0][0])*(t[1][1]-t[0][1]))) / 2
			samples = append(samples, sample{z, a})
		}
	}
	sort.Slice(samples, func(i, j int) bool { return samples[i].z < samples[j].z })
	var levels []floorLevel
	for _, s := range samples {
		if n := len(levels); n > 0 && s.z-levels[n-1].MaxZ <= 0.75 {
			l := &levels[n-1]
			l.Z = float32((float64(l.Z)*l.Area + float64(s.z)*s.area) / max(l.Area+s.area, 1e-9))
			l.Area += s.area
			l.MaxZ = s.z
			l.Members++
			continue
		}
		levels = append(levels, floorLevel{Z: s.z, Area: s.area, MinZ: s.z, MaxZ: s.z, Members: 1})
	}
	return levels
}

func writeNavOBJ(path string, e export) error {
	var b strings.Builder
	fmt.Fprintf(&b, "# map %d centre %.2f,%.2f,%.2f radius %.1f; WoW world coordinates (x,y,z up)\n", e.MapID, e.Center.X, e.Center.Y, e.Center.Z, e.Radius)
	n := 1
	for _, p := range e.Polygons {
		fmt.Fprintf(&b, "o poly_%s_area%d\n", p.Ref, p.Area)
		for _, t := range p.Triangles {
			for _, v := range t {
				fmt.Fprintf(&b, "v %.4f %.4f %.4f\n", v[0], v[1], v[2])
			}
			fmt.Fprintf(&b, "f %d %d %d\n", n, n+1, n+2)
			n += 3
		}
		for _, edge := range p.Boundary {
			a, c := p.Vertices[edge[0]], p.Vertices[edge[1]]
			fmt.Fprintf(&b, "v %.4f %.4f %.4f\nv %.4f %.4f %.4f\nl %d %d\n", a[0], a[1], a[2], c[0], c[1], c[2], n, n+1)
			n += 2
		}
	}
	return os.WriteFile(path, []byte(b.String()), 0o644)
}

func writeTriOBJ(path, name string, tris [][3][3]float32) error {
	var b strings.Builder
	fmt.Fprintf(&b, "o %s\n", name)
	for i, t := range tris {
		for _, v := range t {
			fmt.Fprintf(&b, "v %.4f %.4f %.4f\n", v[0], v[1], v[2])
		}
		fmt.Fprintf(&b, "f %d %d %d\n", 3*i+1, 3*i+2, 3*i+3)
	}
	return os.WriteFile(path, []byte(b.String()), 0o644)
}
