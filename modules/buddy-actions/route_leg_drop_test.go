package buddyactions

import "testing"

func TestRouteLegAllowsAWalkOffDropButNotAClimb(t *testing.T) {
	start, goal := position{-66, 361, -2, 0}, position{-66, 364, -3.5, 0}
	down := []position{start, {-66, 362, -2, 0}, {-66, 362.2, -3.5, 0}, {-66, 363, -3.5, 0}, goal}
	if _, ok := validRouteLeg(down, start, goal); !ok {
		t.Fatal("a 1.5 yd walk-off drop was refused")
	}
	up := []position{goal, {-66, 363, -3.5, 0}, {-66, 362.2, -3.5, 0}, {-66, 362, -2, 0}, start}
	if _, ok := validRouteLeg(up, goal, start); ok {
		t.Fatal("a 1.5 yd climb was accepted")
	}
}
