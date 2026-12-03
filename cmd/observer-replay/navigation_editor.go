package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"syscall"

	"github.com/agent-wow/agent-wow/pkg/buddynav"
)

const navigationEditorManifest = "editor-state.json"

var navigationEditorVersionName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// A materializer creates a complete planner asset directory at outputRoot,
// which must not exist. It owns rollback if materialization itself fails.
// It may be called twice with different output paths and display labels.
type navigationEditorMaterializer func(ctx context.Context, sourceRoot, outputRoot string, source *buddynav.DebugScene, label string) error

type navigationEditorSnapshot struct {
	Mode        string
	Label       string
	Message     string
	Case        buddynav.DebugCase
	Scene       *buddynav.DebugScene
	Baseline    *buddynav.DebugScene
	Root        string // Last selected durable root, including while previewing.
	PreviewRoot string // Temporary planner assets for the current preview.
}

type navigationEditorCheckpoint struct {
	Label   string             `json:"label"`
	AssetID string             `json:"assetId"`
	Case    buddynav.DebugCase `json:"case"`
}

type navigationEditorHistory struct {
	SourceRoot string                       `json:"sourceRoot"`
	Baseline   navigationEditorCheckpoint   `json:"baseline"`
	Applied    []navigationEditorCheckpoint `json:"applied"`
}

type navigationEditorPreview struct {
	root        string
	sample      buddynav.DebugCase
	sourceAsset string
	materialize navigationEditorMaterializer
	scene       *buddynav.DebugScene
	baseline    *buddynav.DebugScene
}

// navigationEditor expects its caller to serialize operations. Checkpoints are
// immutable, and the manifest identifies the selected history after a restart.
type navigationEditor struct {
	dir      string
	lock     *os.File
	costs    []buddynav.DebugCost
	history  navigationEditorHistory
	scene    *buddynav.DebugScene
	baseline *buddynav.DebugScene
	pending  *navigationEditorPreview
	message  string
}

func newNavigationEditor(ctx context.Context, baseRoot string, sample buddynav.DebugCase, editorDir string) (_ *navigationEditor, err error) {
	if baseRoot == "" || editorDir == "" {
		return nil, errors.New("navigation editor requires source and editor directories")
	}
	baseRoot, err = filepath.Abs(baseRoot)
	if err != nil {
		return nil, err
	}
	baseRoot, err = filepath.EvalSymlinks(baseRoot)
	if err != nil {
		return nil, err
	}
	var settings struct {
		Revision buddynav.DebugRevision    `json:"revision"`
		Result   buddynav.DebugApplyResult `json:"result"`
	}
	err = readNavigationJSON(filepath.Join(baseRoot, "revision.json"), &settings)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	e := &navigationEditor{message: "Recorded baseline selected."}
	for _, cost := range settings.Revision.Costs {
		e.costs = append(e.costs, buddynav.DebugCost(cost))
	}
	baseline, err := e.inspect(ctx, baseRoot, sample, "")
	if err != nil {
		return nil, err
	}
	e.dir, err = openNavigationEditorDir(baseRoot, editorDir)
	if err != nil {
		return nil, err
	}
	e.lock, err = lockNavigationEditorDir(e.dir)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = e.close()
		}
	}()
	e.history = navigationEditorHistory{
		SourceRoot: baseRoot,
		Baseline:   navigationEditorCheckpoint{Label: "baseline", AssetID: baseline.AssetID, Case: sample},
	}
	e.scene, e.baseline = baseline, baseline
	var history navigationEditorHistory
	err = readNavigationJSON(filepath.Join(e.dir, navigationEditorManifest), &history)
	if errors.Is(err, os.ErrNotExist) {
		return e, nil
	}
	if err != nil {
		return nil, err
	}
	if history.SourceRoot != baseRoot || !reflect.DeepEqual(history.Baseline, e.history.Baseline) {
		return nil, errors.New("navigation editor history belongs to a different source or case")
	}
	for _, checkpoint := range history.Applied {
		if !validNavigationEditorVersion(checkpoint.Label) || checkpoint.AssetID == "" {
			return nil, errors.New("navigation editor history has an invalid checkpoint")
		}
	}
	if len(history.Applied) != 0 {
		current := history.Applied[len(history.Applied)-1]
		e.scene, e.baseline, err = e.loadCheckpoint(ctx, current)
		if err != nil {
			return nil, err
		}
		e.message = "Saved local version restored."
	}
	e.history = history
	return e, nil
}

func openNavigationEditorDir(baseRoot, dir string) (string, error) {
	path, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	path = filepath.Join(parent, filepath.Base(path))
	for _, name := range []string{".", "maps", "mmaps", "vmaps"} {
		protected, err := filepath.EvalSymlinks(filepath.Join(baseRoot, name))
		if err != nil {
			return "", err
		}
		rel, err := filepath.Rel(protected, path)
		if err != nil {
			return "", err
		}
		if rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "", errors.New("navigation editor must be outside the source assets")
		}
	}
	if err := os.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return "", errors.New("navigation editor directory must be private and cannot be a symlink")
	}
	return path, nil
}

func lockNavigationEditorDir(dir string) (*os.File, error) {
	lock, err := os.OpenFile(filepath.Join(dir, ".editor.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	info, err := lock.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = errors.New("navigation editor lock must be a regular file")
	}
	if err == nil {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	}
	if err != nil {
		_ = lock.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errors.New("navigation editor project is already open")
		}
		return nil, err
	}
	return lock, nil
}

func validNavigationEditorVersion(label string) bool {
	return label != "baseline" && label != navigationEditorManifest && navigationEditorVersionName.MatchString(label)
}

func (e *navigationEditor) current() navigationEditorCheckpoint {
	if len(e.history.Applied) == 0 {
		return e.history.Baseline
	}
	return e.history.Applied[len(e.history.Applied)-1]
}

func (e *navigationEditor) checkpointRoot(checkpoint navigationEditorCheckpoint) string {
	if checkpoint.Label == "baseline" {
		return e.history.SourceRoot
	}
	return filepath.Join(e.dir, checkpoint.Label)
}

func (e *navigationEditor) snapshot() navigationEditorSnapshot {
	current := e.current()
	snapshot := navigationEditorSnapshot{Mode: "baseline", Label: current.Label, Message: e.message, Scene: e.scene,
		Case: current.Case, Baseline: e.baseline, Root: e.checkpointRoot(current)}
	if current.Label != "baseline" {
		snapshot.Mode = "applied"
	}
	if e.pending != nil {
		snapshot.Mode, snapshot.Label = "preview", "preview"
		snapshot.Case = e.pending.sample
		snapshot.Scene, snapshot.Baseline = e.pending.scene, e.pending.baseline
		snapshot.PreviewRoot = e.pending.root
	}
	return snapshot
}

func (e *navigationEditor) close() error {
	err := e.discardPreview()
	if e.lock != nil {
		err = errors.Join(err, e.lock.Close())
		e.lock = nil
	}
	return err
}

func (e *navigationEditor) discardPreview() error {
	if e.pending == nil {
		return nil
	}
	root := e.pending.root
	e.pending = nil
	return os.RemoveAll(filepath.Dir(root))
}

func (e *navigationEditor) inspect(ctx context.Context, root string, sample buddynav.DebugCase, label string) (*buddynav.DebugScene, error) {
	scene, err := buddynav.InspectDebugScene(ctx, root, sample, e.costs)
	if err != nil {
		return nil, err
	}
	scene.Variant = label
	return &scene, nil
}

func (e *navigationEditor) loadCheckpoint(ctx context.Context, checkpoint navigationEditorCheckpoint) (scene, baseline *buddynav.DebugScene, err error) {
	baseline, err = e.inspect(ctx, e.history.SourceRoot, checkpoint.Case, "")
	if err != nil {
		return nil, nil, err
	}
	scene = baseline
	if checkpoint.Label != "baseline" {
		root := e.checkpointRoot(checkpoint)
		info, err := os.Lstat(root)
		if err != nil {
			return nil, nil, err
		}
		if !info.IsDir() {
			return nil, nil, errors.New("saved navigation checkpoint must be a local directory")
		}
		scene, err = e.inspect(ctx, root, checkpoint.Case, checkpoint.Label)
		if err != nil {
			return nil, nil, err
		}
	}
	if scene.AssetID != checkpoint.AssetID {
		return nil, nil, errors.New("navigation checkpoint assets changed outside the editor")
	}
	return scene, baseline, nil
}

func (e *navigationEditor) previewMaterialized(ctx context.Context, materialize navigationEditorMaterializer) (navigationEditorSnapshot, error) {
	return e.previewMaterializedForCase(ctx, e.current().Case, materialize)
}

func (e *navigationEditor) previewMaterializedForCase(ctx context.Context, sample buddynav.DebugCase, materialize navigationEditorMaterializer) (navigationEditorSnapshot, error) {
	if e.lock == nil {
		return e.snapshot(), errors.New("navigation editor project is closed")
	}
	if materialize == nil {
		return e.snapshot(), errors.New("navigation preview requires a materializer")
	}
	current := e.current()
	source, baseline, err := e.loadCheckpoint(ctx, current)
	if err != nil {
		return e.snapshot(), err
	}
	root := e.checkpointRoot(current)
	if !reflect.DeepEqual(sample, current.Case) {
		baseline, err = e.inspect(ctx, e.history.SourceRoot, sample, "")
		if err != nil {
			return e.snapshot(), err
		}
		source = baseline
		if current.Label != "baseline" {
			source, err = e.inspect(ctx, root, sample, current.Label)
			if err != nil {
				return e.snapshot(), err
			}
		}
	}
	tmp, err := os.MkdirTemp(e.dir, ".preview-")
	if err != nil {
		return e.snapshot(), err
	}
	complete := false
	defer func() {
		if !complete {
			_ = os.RemoveAll(tmp)
		}
	}()
	output := filepath.Join(tmp, "assets")
	if err := materialize(ctx, root, output, source, "preview"); err != nil {
		return e.snapshot(), err
	}
	scene, err := e.inspect(ctx, output, sample, "preview")
	if err != nil {
		return e.snapshot(), err
	}
	if scene.AssetID == source.AssetID {
		return e.snapshot(), errors.New("navigation preview did not change the inspected tile assets")
	}
	_ = e.discardPreview()
	e.pending = &navigationEditorPreview{root: output, sample: sample, sourceAsset: source.AssetID, materialize: materialize,
		scene: scene, baseline: baseline}
	e.message = "Local preview ready. Apply to save this version."
	complete = true
	return e.snapshot(), nil
}

func (e *navigationEditor) apply(ctx context.Context, label string) (navigationEditorSnapshot, error) {
	if e.lock == nil {
		return e.snapshot(), errors.New("navigation editor project is closed")
	}
	pending := e.pending
	if pending == nil {
		return e.snapshot(), errors.New("preview a navigation change before applying")
	}
	if !validNavigationEditorVersion(label) {
		return e.snapshot(), errors.New("use a new version name of up to 64 letters, numbers, dots, dashes or underscores")
	}
	root := e.checkpointRoot(e.current())
	source, err := e.inspect(ctx, root, pending.sample, "")
	if err != nil {
		return e.snapshot(), err
	}
	if source.AssetID != pending.sourceAsset {
		return e.snapshot(), errors.New("navigation source changed since the preview")
	}
	checkpoint := navigationEditorCheckpoint{Label: label, AssetID: pending.scene.AssetID, Case: pending.sample}
	output := e.checkpointRoot(checkpoint)
	if _, err := os.Lstat(output); !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			err = fmt.Errorf("navigation version %q already exists", label)
		}
		return e.snapshot(), err
	}
	if err := pending.materialize(ctx, root, output, source, label); err != nil {
		return e.snapshot(), err
	}
	complete := false
	defer func() {
		if !complete {
			_ = os.RemoveAll(output)
		}
	}()
	scene, baseline, err := e.loadCheckpoint(ctx, checkpoint)
	if err != nil {
		return e.snapshot(), err
	}
	history := e.history
	history.Applied = append(history.Applied, checkpoint)
	if err := e.saveHistory(ctx, history); err != nil {
		return e.snapshot(), err
	}
	complete = true
	_ = e.discardPreview()
	e.history, e.scene, e.baseline = history, scene, baseline
	e.message = "Local version saved."
	return e.snapshot(), nil
}

func (e *navigationEditor) undo(ctx context.Context) (navigationEditorSnapshot, error) {
	if e.lock == nil {
		return e.snapshot(), errors.New("navigation editor project is closed")
	}
	history := e.history
	checkpoint := e.current()
	undoApplied := e.pending == nil && len(history.Applied) != 0
	if undoApplied {
		history.Applied = history.Applied[:len(history.Applied)-1]
		checkpoint = history.Baseline
		if len(history.Applied) != 0 {
			checkpoint = history.Applied[len(history.Applied)-1]
		}
	}
	scene, baseline, err := e.loadCheckpoint(ctx, checkpoint)
	if err != nil {
		return e.snapshot(), err
	}
	message := "Recorded baseline already selected."
	if undoApplied {
		if err := e.saveHistory(ctx, history); err != nil {
			return e.snapshot(), err
		}
		message = "Previous checkpoint restored. The named version is still on disk."
	} else if e.pending != nil {
		message = "Preview discarded."
	}
	_ = e.discardPreview()
	e.history, e.scene, e.baseline = history, scene, baseline
	e.message = message
	return e.snapshot(), nil
}

func (e *navigationEditor) saveHistory(ctx context.Context, history navigationEditorHistory) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	file, err := os.CreateTemp(e.dir, ".editor-state-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	err = json.NewEncoder(file).Encode(history)
	if err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(e.dir, navigationEditorManifest))
}
