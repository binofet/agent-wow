package main

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/agent-wow/agent-wow/pkg/buddynav"
)

//go:embed navview/*
var navigationPage embed.FS

type navViewport struct {
	mu     sync.Mutex
	editor *navigationEditor
	sample buddynav.DebugCase
	token  string
}

type navViewportState struct {
	Token   string               `json:"token"`
	Mode    string               `json:"mode"`
	Label   string               `json:"label"`
	Message string               `json:"message"`
	Sample  buddynav.DebugCase   `json:"sample"`
	Case    buddynav.DebugCase   `json:"case"`
	Scene   *buddynav.DebugScene `json:"scene"`
	Before  *buddynav.DebugScene `json:"before,omitempty"`
}

type navViewportPolygon struct {
	buddynav.DebugPolygon
	Triangles [][3][3]float32              `json:"triangles"`
	Edges     []buddynav.DebugBoundaryEdge `json:"edges,omitempty"`
	Added     bool                         `json:"added,omitempty"`
}

type navViewportDrag struct {
	Token   string                    `json:"token"`
	Binding buddynav.DebugExtrudeEdit `json:"binding"`
	MapID   uint32                    `json:"mapId"`
	Anchor  buddynav.Point            `json:"anchor"`
}

func serveNavigationViewport(ctx context.Context, base string, sample buddynav.DebugCase, editorDir, ip string, port int) error {
	editor, err := newNavigationEditor(ctx, base, sample, editorDir)
	if err != nil {
		return err
	}
	listener, err := listenLocalAt(ip, port)
	if err != nil {
		_ = editor.close()
		return fmt.Errorf("3D workbench listener: %w", err)
	}
	defer listener.Close()
	view := &navViewport{editor: editor, sample: sample, token: rand.Text()}
	server := &http.Server{ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 20 * time.Second}
	host := listener.Addr().String()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, navigationPage, "navview/index.html")
	})
	mux.HandleFunc("GET /workbench.js", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, navigationPage, "navview/workbench.js")
	})
	mux.HandleFunc("GET /api/state", view.handleState)
	mux.HandleFunc("GET /api/region", view.handleRegion)
	mux.HandleFunc("POST /api/preview", view.handlePreview)
	mux.HandleFunc("POST /api/apply", view.handleApply)
	mux.HandleFunc("POST /api/undo", view.handleUndo)
	mux.HandleFunc("POST /api/query", view.handleQuery)
	server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The workbench serves one local origin. Regular browser navigation
		// can load the view. Mutations must come from its own script.
		if r.Host != host || r.Method == http.MethodPost &&
			(r.Header.Get("Origin") != "http://"+host || r.Header.Get("Content-Type") != "application/json") {
			http.Error(w, "Open the workbench at its local address.", http.StatusForbidden)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'")
		mux.ServeHTTP(w, r)
	})
	fmt.Printf("3D Navigation Workbench http://%s/\n", host)
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(done)
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if server.Shutdown(shutdownCtx) != nil {
			_ = server.Close()
		}
	})
	defer func() {
		if !stop() {
			<-done
		}
		// Sweep the preview only after any canceled request has left the editor.
		view.mu.Lock()
		defer view.mu.Unlock()
		_ = editor.close()
	}()
	err = server.Serve(listener)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func writeViewportJSON(w http.ResponseWriter, data any, err error) {
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		data = map[string]string{"error": err.Error()}
	}
	_ = json.NewEncoder(w).Encode(data)
}

func readViewportJSON(w http.ResponseWriter, r *http.Request, value any) error {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return errors.New("Edit request contains extra data.")
	}
	return nil
}

func (v *navViewport) state(s navigationEditorSnapshot, before *buddynav.DebugScene) navViewportState {
	return navViewportState{v.token, s.Mode, s.Label, s.Message, v.sample, s.Case, s.Scene, before}
}

// compareToken runs with mu held. An action applies only to the version the
// browser rendered, including when multiple tabs share a local project.
func (v *navViewport) compareToken(token string) error {
	if token == "" || token != v.token {
		return errors.New("The project changed in another view. Reload before editing.")
	}
	return nil
}

func (v *navViewport) handleState(w http.ResponseWriter, r *http.Request) {
	v.mu.Lock()
	snapshot := v.editor.snapshot()
	state := v.state(snapshot, nil)
	if snapshot.Mode != "baseline" {
		state.Before = snapshot.Baseline
	}
	v.mu.Unlock()
	writeViewportJSON(w, state, nil)
}

func viewportGeometryRoot(s navigationEditorSnapshot) string {
	if s.PreviewRoot != "" {
		return s.PreviewRoot
	}
	return s.Root
}

func (v *navViewport) handleRegion(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	mapID, mapErr := strconv.ParseUint(q.Get("map"), 10, 32)
	x, xErr := strconv.ParseFloat(q.Get("x"), 32)
	y, yErr := strconv.ParseFloat(q.Get("y"), 32)
	z, zErr := strconv.ParseFloat(q.Get("z"), 32)
	if errors.Join(mapErr, xErr, yErr, zErr) != nil {
		writeViewportJSON(w, nil, errors.New("Enter a map ID and world X, Y and Z."))
		return
	}
	center := buddynav.Point{X: float32(x), Y: float32(y), Z: float32(z)}
	v.mu.Lock()
	defer v.mu.Unlock()
	state := v.editor.snapshot()
	scene, err := buddynav.InspectDebugRegion(r.Context(), viewportGeometryRoot(state), uint32(mapID), center, 40)
	if err != nil {
		writeViewportJSON(w, nil, err)
		return
	}
	result := struct {
		AssetID            string               `json:"assetId"`
		Polys              []navViewportPolygon `json:"polygons"`
		Tiles              []buddynav.DebugTile `json:"tiles"`
		Context            [][3][3]float32      `json:"context,omitempty"`
		ContextUnavailable bool                 `json:"contextUnavailable"`
		ContextPartial     bool                 `json:"contextPartial"`
	}{AssetID: scene.AssetID, Polys: make([]navViewportPolygon, 0, len(scene.Polygons)), Tiles: scene.Tiles}
	type polygonKey struct {
		tile  string
		index int
	}
	known := make(map[polygonKey]bool)
	if state.Mode != "baseline" {
		baseline, err := buddynav.InspectDebugRegion(r.Context(), v.editor.history.SourceRoot, uint32(mapID), center, 40)
		if err != nil {
			writeViewportJSON(w, nil, err)
			return
		}
		for _, p := range baseline.Polygons {
			known[polygonKey{p.Tile, p.Index}] = true
		}
	}
	for _, p := range scene.Polygons {
		added := state.Mode != "baseline" && !known[polygonKey{p.Tile, p.Index}]
		result.Polys = append(result.Polys, navViewportPolygon{p, p.Surface, p.Edges, added})
	}
	var ctxErr error
	result.Context, ctxErr = buddynav.InspectDebugContext(r.Context(), v.editor.history.SourceRoot, uint32(mapID), center, 40)
	result.ContextUnavailable = len(result.Context) == 0
	result.ContextPartial = ctxErr != nil && !result.ContextUnavailable
	writeViewportJSON(w, result, nil)
}

func (v *navViewport) handlePreview(w http.ResponseWriter, r *http.Request) {
	var edit navViewportDrag
	if err := readViewportJSON(w, r, &edit); err != nil {
		writeViewportJSON(w, nil, err)
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if err := v.compareToken(edit.Token); err != nil {
		writeViewportJSON(w, nil, err)
		return
	}
	ctx := r.Context()
	prior := v.editor.snapshot()
	if prior.Mode == "preview" {
		writeViewportJSON(w, nil, errors.New("Apply or undo the current preview before making another edit."))
		return
	}
	scene, err := buddynav.InspectDebugRegion(ctx, prior.Root, edit.MapID, edit.Anchor, 6)
	if err != nil {
		writeViewportJSON(w, nil, err)
		return
	}
	original, err := viewportPickedPolygon(scene, edit.Binding)
	if err != nil {
		writeViewportJSON(w, nil, err)
		return
	}
	a := original.Vertices[edit.Binding.Edge]
	b := original.Vertices[(edit.Binding.Edge+1)%len(original.Vertices)]
	newA, newB := edit.Binding.Vertices[0], edit.Binding.Vertices[1]
	to := buddynav.Point{X: (a[0] + b[0] + newA[0] + newB[0]) / 4, Y: (a[1] + b[1] + newA[1] + newB[1]) / 4, Z: (a[2] + b[2] + newA[2] + newB[2]) / 4}
	var from [3]float32
	triangle := original.Surface[edit.Binding.Detail]
	for _, p := range triangle {
		for i := range p {
			from[i] += p[i] / 3
		}
	}
	sample := buddynav.DebugCase{MapID: edit.MapID, Pad: 8, Actors: []buddynav.DebugActorInput{
		{Name: "Selected triangle", Feet: buddynav.Point{X: from[0], Y: from[1], Z: from[2]}},
		{Name: "Extension", Feet: to},
	}}
	before, err := buddynav.InspectDebugScene(ctx, prior.Root, sample, v.editor.costs)
	if err != nil {
		writeViewportJSON(w, nil, err)
		return
	}
	next, err := v.editor.previewMaterializedForCase(ctx, sample, func(ctx context.Context, source, output string, scene *buddynav.DebugScene, label string) error {
		_, err := buddynav.ApplyDebugRevision(ctx, source, output, scene.AssetID, buddynav.DebugRevision{
			AssetID: scene.AssetID, Label: label, Extrusions: []buddynav.DebugExtrudeEdit{edit.Binding},
		})
		return err
	})
	if err == nil {
		v.token = rand.Text()
	}
	writeViewportJSON(w, v.state(next, &before), err)
}

func viewportPickedPolygon(scene buddynav.DebugScene, binding buddynav.DebugExtrudeEdit) (buddynav.DebugPolygon, error) {
	for _, p := range scene.Polygons {
		if p.Tile != binding.Tile || p.Index != binding.Index {
			continue
		}
		for _, tile := range scene.Tiles {
			if tile.ID == p.Tile && (tile.File != binding.File || tile.Hash != binding.Hash) {
				return buddynav.DebugPolygon{}, errors.New("This tile changed. Select its boundary again.")
			}
		}
		for _, edge := range p.Edges {
			if edge.Index == binding.Edge {
				for _, tri := range edge.Details {
					if tri == binding.Detail {
						return p, nil
					}
				}
			}
		}
	}
	return buddynav.DebugPolygon{}, errors.New("Select a detail triangle on an open edge of the current copied mesh.")
}

type navViewportMutation struct {
	Token string `json:"token"`
}

func (v *navViewport) handleApply(w http.ResponseWriter, r *http.Request) {
	var input navViewportMutation
	if err := readViewportJSON(w, r, &input); err != nil {
		writeViewportJSON(w, nil, err)
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if err := v.compareToken(input.Token); err != nil {
		writeViewportJSON(w, nil, err)
		return
	}
	label := "edit-" + time.Now().UTC().Format("20060102-150405.000000000")
	state, err := v.editor.apply(r.Context(), label)
	if err == nil {
		v.token = rand.Text()
	}
	writeViewportJSON(w, v.state(state, state.Baseline), err)
}

func (v *navViewport) handleUndo(w http.ResponseWriter, r *http.Request) {
	var input navViewportMutation
	if err := readViewportJSON(w, r, &input); err != nil {
		writeViewportJSON(w, nil, err)
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if err := v.compareToken(input.Token); err != nil {
		writeViewportJSON(w, nil, err)
		return
	}
	state, err := v.editor.undo(r.Context())
	if err == nil {
		v.token = rand.Text()
	}
	writeViewportJSON(w, v.state(state, nil), err)
}

func (v *navViewport) handleQuery(w http.ResponseWriter, r *http.Request) {
	var sample buddynav.DebugCase
	if err := readViewportJSON(w, r, &sample); err != nil {
		writeViewportJSON(w, nil, err)
		return
	}
	for _, actor := range sample.Actors {
		if strings.TrimSpace(actor.Name) == "" {
			writeViewportJSON(w, nil, errors.New("Name each route endpoint."))
			return
		}
	}
	sample.Baseline = nil
	v.mu.Lock()
	defer v.mu.Unlock()
	current := v.editor.snapshot()
	query, err := buddynav.InspectDebugScene(r.Context(), viewportGeometryRoot(current), sample, v.editor.costs)
	writeViewportJSON(w, query, err)
}
