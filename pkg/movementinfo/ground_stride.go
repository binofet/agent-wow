package movementinfo

import (
	"math"
	"time"
)

// GroundStride is the next straight portion of an already entered native
// ground route. The endpoint can be an earlier corner or a height boundary.
type GroundStride struct {
	End   FollowPosition
	Speed float32
}

// GroundStrideHorizon is the longest interval the ground controller can
// advance on the same route between physical movement frames.
const GroundStrideHorizon = 600 * time.Millisecond

// At locates an interruption after the physical write, before a turn or the
// controller's late-tick cutoff. Both slope and direction come from the
// measured segment. A forward flag by itself carries neither.
func (g GroundStride) At(start Info, elapsed time.Duration) (Info, bool) {
	if elapsed < 0 || elapsed > GroundStrideHorizon || !start.AllFinite() || !g.End.Valid() ||
		!finite(g.Speed) || g.Speed < .1 || g.Speed > 14 || start.Flags != 1 || start.ExtraFlags != 0 ||
		start.FallTime != 0 || start.TransportPresent || start.JumpPresent || start.PitchPresent {
		return Info{}, false
	}
	dx, dy, dz := float64(g.End[0])-float64(start.X), float64(g.End[1])-float64(start.Y), float64(g.End[2])-float64(start.Z)
	length := math.Hypot(math.Hypot(dx, dy), dz)
	sin, cos := math.Sincos(float64(start.Orientation))
	// followStride permits one centimetre of deviation across collinear mesh
	// samples. Never progress in the opposite direction or through a turn.
	travel := float64(g.Speed) * elapsed.Seconds()
	if length < .005 || length > float64(g.Speed)*GroundStrideHorizon.Seconds()+.001 ||
		math.Abs(dz) > 2 || dx*cos+dy*sin <= 0 || math.Abs(dx*sin-dy*cos) > .011 ||
		travel > length+.001 {
		return Info{}, false
	}
	fraction := math.Min(1, travel/length)
	start.X = float32(float64(start.X) + fraction*dx)
	start.Y = float32(float64(start.Y) + fraction*dy)
	start.Z = float32(float64(start.Z) + fraction*dz)
	return start, true
}
