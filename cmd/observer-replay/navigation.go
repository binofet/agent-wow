package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/agent-wow/agent-wow/pkg/buddynav"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

const navigationRealm = "Buddy Navigation"

type navigationFlags struct {
	root, sample, lua, revision, version *string
	geometry, editorDir                  *string
	worldDisplay                         *uint
	webPort                              *int
	modelManifest                        *string
	useSavedCosts                        *bool
	prepareOnly                          *bool
}

func registerNavigationFlags() navigationFlags {
	return navigationFlags{
		root:          flag.String("nav-root", "", "local client navigation assets for the isolated workbench"),
		sample:        flag.String("nav-case", "", "local JSON with mapId and observed actors; last actor is the destination"),
		lua:           flag.String("nav-lua", "", "generate or verify Data.lua for the navigation addon in a private viewer copy"),
		revision:      flag.String("nav-revision", "", "local workbench revision JSON to validate and apply"),
		version:       flag.String("nav-version", "", "new local version directory for a workbench revision"),
		editorDir:     flag.String("nav-editor-dir", "", "private directory for the local workbench edit history"),
		geometry:      flag.String("nav-geometry", "", "write the actual Detour detail triangles as world-space JSON"),
		webPort:       flag.Int("nav-web-port", 0, "start the separate direct 3D navigation editor at this loopback HTTP port"),
		worldDisplay:  flag.Uint("nav-world-display", 0, "display ID of a locally installed navigation surface model; isolated viewer only"),
		modelManifest: flag.String("nav-model-manifest", "", "model manifest matching --nav-geometry and --nav-world-display"),
		useSavedCosts: flag.Bool("nav-use-version-costs", false, "re-query a materialized version with its recorded query-only costs"),
		prepareOnly:   flag.Bool("nav-prepare-only", false, "prepare assets and diagnostics without starting a synthetic realm"),
	}
}

func (n navigationFlags) requested() bool {
	return *n.root != "" || *n.sample != "" || *n.lua != "" || *n.revision != "" || *n.version != "" || *n.geometry != "" || *n.editorDir != "" || *n.webPort != 0 || *n.worldDisplay != 0 || *n.modelManifest != "" || *n.useSavedCosts || *n.prepareOnly
}

func (n navigationFlags) run(ctx context.Context, ip string, authPort, worldPort int, trace, keepOpen bool) error {
	if *n.root == "" || *n.sample == "" || (*n.revision == "") != (*n.version == "") {
		return errors.New("navigation workbench requires --nav-root and --nav-case; --nav-revision and --nav-version go together")
	}
	if *n.useSavedCosts && *n.revision != "" {
		return errors.New("open saved version costs separately from applying a new revision")
	}
	if *n.webPort != 0 && (*n.editorDir == "" || *n.worldDisplay != 0 || *n.revision != "" || *n.prepareOnly || *n.lua != "" || *n.geometry != "" || *n.useSavedCosts) {
		return errors.New("the direct 3D editor requires --nav-editor-dir and runs separately from the native scene and offline export")
	}
	if *n.webPort == 0 && !*n.prepareOnly && *n.lua == "" {
		return errors.New("serving the navigation workbench requires --nav-lua for the private viewer addon")
	}
	if *n.worldDisplay > math.MaxUint32 || *n.worldDisplay != 0 && *n.prepareOnly {
		return errors.New("navigation world display requires a valid ID and an isolated serving session")
	}
	if (*n.worldDisplay != 0) != (*n.modelManifest != "") || (*n.worldDisplay != 0 && *n.geometry == "") {
		return errors.New("navigation world model needs --nav-world-display, --nav-model-manifest and --nav-geometry")
	}
	var sample buddynav.DebugCase
	if err := readNavigationJSON(*n.sample, &sample); err != nil {
		return err
	}
	root := *n.root
	if *n.webPort != 0 {
		return serveNavigationViewport(ctx, root, sample, *n.editorDir, ip, *n.webPort)
	}
	var settings buddynav.DebugRevision
	if *n.useSavedCosts {
		manifest := struct {
			Revision buddynav.DebugRevision    `json:"revision"`
			Result   buddynav.DebugApplyResult `json:"result"`
		}{}
		if err := readNavigationJSON(filepath.Join(root, "revision.json"), &manifest); err != nil {
			return err
		}
		if manifest.Revision.AssetID == "" {
			return errors.New("navigation version has no recorded asset identity")
		}
		settings = manifest.Revision
	}
	scene, err := inspectNavigationVersion(ctx, root, sample, settings)
	if err != nil {
		return err
	}
	if *n.revision != "" {
		var revision buddynav.DebugRevision
		if err := readNavigationJSON(*n.revision, &revision); err != nil {
			return err
		}
		applied, err := buddynav.ApplyDebugRevision(ctx, root, *n.version, scene.AssetID, revision)
		if err != nil {
			return err
		}
		fmt.Printf("Local revision %s: %d copied tiles, %d applied area volumes\n", applied.OutputDir, len(applied.Files), applied.AppliedVolumes)
		if applied.Drafts.Links != 0 || applied.Drafts.Volumes != 0 || len(revision.Costs) != 0 {
			fmt.Printf("Preview costs %d; draft-only volumes %d and links %d\n", len(revision.Costs), applied.Drafts.Volumes, applied.Drafts.Links)
		}
		settings = revision
		scene, err = inspectNavigationVersion(ctx, *n.version, sample, settings)
		if err != nil {
			return err
		}
	}
	if scene.Baseline != nil {
		b := scene.Baseline
		fmt.Printf("Recorded baseline case · %s · baseline main %s · probe file %s\n", b.Source, b.Main, b.ProbeTime)
		if b.FeetTime == "" {
			fmt.Println("Original feet observation time is unavailable.")
		}
	}
	if scene.Variant != "" {
		fmt.Printf("Local trial %s · %d saved query-only area costs\n", scene.Variant, len(settings.Costs))
	}
	if *n.lua != "" {
		if err := writeNavigationLua(*n.lua, scene); err != nil {
			return err
		}
	}
	if *n.geometry != "" {
		geometry, err := navigationGeometry(scene)
		if err != nil {
			return err
		}
		if *n.modelManifest != "" {
			if err := verifyNavigationModel(*n.modelManifest, geometry, scene, uint32(*n.worldDisplay)); err != nil {
				return err
			}
		}
		if err := writeNavigationOutput(*n.geometry, geometry); err != nil {
			return err
		}
	}
	fmt.Printf("Navigation map %d · %d real polygons · %d Detour tiles\n", scene.MapID, len(scene.Polygons), len(scene.Tiles))
	for _, route := range scene.Routes {
		fmt.Printf("%s: %s\n", route.Name, route.Status)
		if route.PlannerRefusal != "" {
			fmt.Printf("  %s\n", route.PlannerRefusal)
		}
	}
	if *n.prepareOnly {
		return nil
	}
	start, goal := sample.Actors[0].Feet, sample.Actors[len(sample.Actors)-1].Feet
	facing := float32(math.Atan2(float64(goal.Y-start.Y), float64(goal.X-start.X)))
	actor := ViewCharacter{GUID: 1, Name: "Surveyor", Race: 1, Class: 1, Level: 40, Health: 100, MaxHealth: 100}
	if sample.MapID == 0 {
		actor.ZoneID = 11
	}
	view := navigationScene{actor: actor, pose: ViewPose{MapID: sample.MapID, X: start.X, Y: start.Y, Z: start.Z, Orientation: facing}, worldDisplay: uint32(*n.worldDisplay)}
	if *n.editorDir != "" {
		if *n.revision != "" {
			root = *n.version
		}
		editor, err := newNavigationEditor(ctx, root, sample, *n.editorDir)
		if err != nil {
			return err
		}
		defer editor.close()
		view.wire = &navigationWire{editor: editor, player: actor}
	}
	return serveObserver(ctx, view, navigationRealm, ip, authPort, worldPort, trace, keepOpen, -1)
}

func inspectNavigationVersion(ctx context.Context, root string, sample buddynav.DebugCase, settings buddynav.DebugRevision) (buddynav.DebugScene, error) {
	costs := make([]buddynav.DebugCost, 0, len(settings.Costs))
	for _, cost := range settings.Costs {
		costs = append(costs, buddynav.DebugCost(cost))
	}
	scene, err := buddynav.InspectDebugScene(ctx, root, sample, costs)
	if settings.AssetID != "" {
		scene.Variant = settings.Label
		if scene.Variant == "" {
			scene.Variant = "Unnamed revision"
		}
	}
	return scene, err
}

func readNavigationJSON(name string, dest any) error {
	data, err := readNavigationFile(name, 1<<20)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dest); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return errors.New("navigation JSON has extra content")
	}
	return nil
}

func readNavigationFile(name string, limit int64) ([]byte, error) {
	info, err := os.Stat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errors.New("navigation input must be a bounded regular file")
	}
	file, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if int64(len(data)) > limit {
		return nil, errors.New("navigation input exceeds size limit")
	}
	return data, err
}

func writeNavigationLua(name string, scene buddynav.DebugScene) error {
	data, err := json.Marshal(scene)
	if err != nil {
		return err
	}
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	var buf bytes.Buffer
	buf.WriteString("-- Generated from local client Detour assets. World units are yards.\nWarcraftBuddyNavData = ")
	writeLuaValue(&buf, value)
	buf.WriteByte('\n')
	return writeNavigationOutput(name, buf.Bytes())
}

func navigationGeometry(scene buddynav.DebugScene) ([]byte, error) {
	type polygon struct {
		Ref       string          `json:"ref"`
		Flags     uint16          `json:"flags"`
		Area      uint8           `json:"area"`
		Vertices  [][3]float32    `json:"vertices"`
		Triangles [][3][3]float32 `json:"triangles"`
	}
	data := struct {
		MapID    uint32     `json:"mapId"`
		Anchor   [3]float32 `json:"anchor"`
		Polygons []polygon  `json:"polygons"`
	}{MapID: scene.MapID, Anchor: scene.Actors[0].Feet}
	for _, p := range scene.Polygons {
		data.Polygons = append(data.Polygons, polygon{p.Ref, p.Flags, p.Area, p.Vertices, p.Surface})
	}
	raw, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

func verifyNavigationModel(name string, geometry []byte, scene buddynav.DebugScene, display uint32) error {
	data, err := readNavigationFile(name, 1<<20)
	if err != nil {
		return err
	}
	var manifest struct {
		MapID     *uint32    `json:"mapId"`
		DisplayID uint32     `json:"displayId"`
		Anchor    [3]float32 `json:"anchor"`
		SHA256    string     `json:"sourceSha256"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		return err
	}
	if manifest.DisplayID != display || manifest.MapID == nil || *manifest.MapID != scene.MapID ||
		manifest.Anchor != scene.Actors[0].Feet || manifest.SHA256 != fmt.Sprintf("%x", sha256.Sum256(geometry)) {
		return errors.New("navigation world model manifest does not match these Detour triangles and anchor")
	}
	return nil
}

func writeNavigationOutput(name string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(name), ".nav-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(data)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return err
	}
	err = os.Link(f.Name(), name)
	if errors.Is(err, os.ErrExist) {
		previous, err := readNavigationFile(name, int64(len(data)))
		if err != nil {
			return err
		}
		if !bytes.Equal(previous, data) {
			return errors.New("existing navigation output describes a different scene; choose a new output file")
		}
		return nil
	}
	return err
}

func writeLuaValue(w *bytes.Buffer, value any) {
	switch value := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(value))
		for k := range value {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		w.WriteByte('{')
		for _, key := range keys {
			w.WriteByte('[')
			writeLuaValue(w, key)
			w.WriteString("]=")
			writeLuaValue(w, value[key])
			w.WriteString(",\n")
		}
		w.WriteByte('}')
	case []any:
		w.WriteByte('{')
		for _, entry := range value {
			writeLuaValue(w, entry)
			w.WriteString(",\n")
		}
		w.WriteByte('}')
	case string:
		w.WriteByte('"')
		for _, r := range value {
			if strings.ContainsRune("\"\\", r) {
				w.WriteByte('\\')
				w.WriteRune(r)
			} else if r < 32 || r == 127 {
				fmt.Fprintf(w, "\\%03d", r)
			} else {
				w.WriteRune(r)
			}
		}
		w.WriteByte('"')
	case bool, float64:
		fmt.Fprint(w, value)
	default:
		w.WriteString("nil")
	}
}

type navigationScene struct {
	wire         *navigationWire
	actor        ViewCharacter
	pose         ViewPose
	worldDisplay uint32
}

func (s navigationScene) characterGUID() uint64 { return s.actor.GUID }

func (s navigationScene) characterList() []byte { return liveCharacterList(s.actor, s.pose) }

func (s navigationScene) send(ctx context.Context, world *worldWire) error {
	if err := world.write(opcode.SMSGLoginVerifyWorld, liveWorldPosition(s.pose)); err != nil {
		return err
	}
	if err := world.write(opcode.SMSGAccountDataTimes, viewerAccountDataTimes(0xea)); err != nil {
		return err
	}
	if err := world.write(opcode.SMSGUpdateObject, liveSelfCreate(s.actor, s.pose, 0)); err != nil {
		return err
	}
	if err := world.write(opcode.SMSGClientControlUpdate, append(packedGUID(s.actor.GUID), 1)); err != nil {
		return err
	}
	if err := world.write(opcode.SMSGTimeSyncReq, make([]byte, 4)); err != nil {
		return err
	}
	if s.worldDisplay != 0 {
		anchor := s.pose
		anchor.Orientation = 0
		const geometryGUID = 0xF110000001000001
		packet := navigationObjectUpdate(geometryGUID, s.worldDisplay, anchor)
		if packet == nil {
			return errors.New("cannot place the local navigation surface")
		}
		if err := world.write(opcode.SMSGUpdateObject, packet); err != nil {
			return err
		}
	}
	<-ctx.Done()
	return ctx.Err()
}

// Only the synthetic Surveyor's own poses are useful for native control QA.
func (s navigationScene) traceMovement(op uint32, body []byte) {
	switch op {
	case opcode.MSGMoveStop, opcode.MSGMoveStopTurn, opcode.MSGMoveStopStrafe, opcode.MSGMoveSetFacing, opcode.MSGMoveFallLand:
		self := packedGUID(s.actor.GUID)
		if len(body) < len(self)+26 || !bytes.Equal(body[:len(self)], self) {
			return
		}
		pose := body[len(self)+10 : len(self)+26]
		if validPose(pose) {
			coord := func(i int) float32 { return math.Float32frombits(binary.LittleEndian.Uint32(pose[4*i:])) }
			log.Printf("Surveyor %s position %.3f %.3f %.3f facing %.3f", opcode.WorldName(op), coord(0), coord(1), coord(2), coord(3))
		}
	}
}
