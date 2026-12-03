package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/buddynav"
)

func TestNavigationOutputIsIdempotentAndPreservesOtherScenes(t *testing.T) {
	name := filepath.Join(t.TempDir(), "Data.lua")
	payload := []byte("WarcraftBuddyNavData = {}\n")
	if err := writeNavigationOutput(name, payload); err != nil {
		t.Fatal(err)
	}
	if err := writeNavigationOutput(name, payload); err != nil {
		t.Fatal(err)
	}
	if err := writeNavigationOutput(name, append(bytes.Clone(payload), 'x')); err == nil {
		t.Fatal("overwrote an existing scene")
	}
	got, err := os.ReadFile(name)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("expected original output, got %q, %v", got, err)
	}
}

func TestNavigationModelManifestBindsDisplayToGeometryAndAnchor(t *testing.T) {
	name := filepath.Join(t.TempDir(), "model.json")
	scene := buddynav.DebugScene{Actors: []buddynav.DebugActor{{Feet: [3]float32{-30, 50, 5}}}}
	geometry, err := navigationGeometry(scene)
	if err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf(`{"mapId":0,"displayId":20000,"anchor":[-30,50,5],"sourceSha256":"%x"}`, sha256.Sum256(geometry))
	if err := os.WriteFile(name, []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	if err := verifyNavigationModel(name, geometry, scene, 20000); err != nil {
		t.Fatal(err)
	}
	if err := verifyNavigationModel(name, geometry, scene, 20001); err == nil {
		t.Fatal("accepted the wrong display ID")
	}
	different := append(bytes.Clone(geometry), '\n')
	if err := verifyNavigationModel(name, different, scene, 20000); err == nil {
		t.Fatal("accepted an asset baked from other geometry")
	}
	scene.Actors[0].Feet[2] += 1
	if err := verifyNavigationModel(name, geometry, scene, 20000); err == nil {
		t.Fatal("accepted a displaced world anchor")
	}
}
