package buddynav

import (
	"math"
	"testing"
)

// Dire Maul West's garden has slabs whose top is a little over half a yard
// above the navmesh height. A probe that starts .5 yd above the mesh misses
// them; the body then had "no physical floor" and could not route anywhere.
func TestPhysicalFloorAcceptsASurfaceJustOverHalfAYardAboveTheMesh(t *testing.T) {
	mesh := float32(-2.5095394)
	if h, err := selectPhysicalFloor(mesh, float32(math.NaN()), -1.9831, true); err != nil || h != -1.9831 {
		t.Fatalf("surface .53 yd above the mesh refused: %v %v", h, err)
	}
	if _, err := selectPhysicalFloor(mesh, float32(math.NaN()), mesh+floorMeshAbove+.1, true); err == nil {
		t.Fatal("a surface more than a yard above the mesh became its floor")
	}
}

// A leg may step down a short lip the navmesh joins, never up one.
func TestRecoveryLegAllowsAWalkOffDropButNotAClimb(t *testing.T) {
	w, err := newMapWindow(429, Point{-66, 361, -2}, Point{-66, 366, -3.5})
	if err != nil {
		t.Fatal(err)
	}
	start, goal := Point{-66, 361, -2}, Point{-66, 364, -3.5}
	down := []Point{start, {-66, 362, -2}, {-66, 362.2, -3.5}, {-66, 363, -3.5}, goal}
	if !validRecoveryLeg(down, w, start, goal, goal) {
		t.Fatal("a 1.5 yd walk-off drop was refused")
	}
	up := []Point{goal, {-66, 363, -3.5}, {-66, 362.2, -3.5}, {-66, 362, -2}, start}
	if validRecoveryLeg(up, w, goal, start, start) {
		t.Fatal("a 1.5 yd climb was accepted")
	}
	deep := []Point{start, {-66, 362, -2}, {-66, 362.2, -3.8}, goal}
	if validRecoveryLeg(deep, w, start, goal, goal) {
		t.Fatal("a drop past MaxWalkOffDrop was accepted")
	}
}
