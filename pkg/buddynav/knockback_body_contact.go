package buddynav

import (
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"math"
	"time"
)

// These are the existing local foot/torso/head clearance dimensions. They
// approximate the body; a unit's combat reach is not its collision height.
const (
	knockbackBodyRadius = .25
	knockbackBodyHeight = 1.7
)

// Clip the actual scene triangle against each advancing rectangular body face
// over one short movement chord. Fractions outside [0,1] mean no contact.
// Testing the face interior includes a short obstacle edge that all four
// translated corners could miss.
func knockbackTriangleContact(a, b, c, step Point) (side, cap float32) {
	delta := [3]float64{float64(step.X), float64(step.Y), float64(step.Z)}
	low := [3]float64{-knockbackBodyRadius, -knockbackBodyRadius, .1}
	high := [3]float64{knockbackBodyRadius, knockbackBodyRadius, knockbackBodyHeight}
	side, cap = math.MaxFloat32, math.MaxFloat32
	for axis, motion := range delta {
		if motion == 0 || axis == 2 && motion < 0 {
			continue
		}
		face := high[axis]
		if motion < 0 {
			face = low[axis]
		}
		u, v := (axis+1)%3, (axis+2)%3
		// Coordinates t,u,v describe the moving rectangle. Since the
		// transformation is affine, clipping the triangle gives every time
		// in the chord at which it intersects that body face.
		project := func(p Point) [3]float64 {
			q := [3]float64{float64(p.X), float64(p.Y), float64(p.Z)}
			t := (q[axis] - face) / motion
			return [3]float64{t, q[u] - t*delta[u], q[v] - t*delta[v]}
		}
		var first, second [12][3]float64
		polygon := first[:3]
		polygon[0], polygon[1], polygon[2] = project(a), project(b), project(c)
		scratch := second[:0]
		bounds := [3][2]float64{{0, 1}, {low[u], high[u]}, {low[v], high[v]}}
		for n, band := range bounds {
			for edge, limit := range band {
				if len(polygon) == 0 {
					break
				}
				sign := 1.
				if edge == 1 {
					sign = -1
				}
				last := polygon[len(polygon)-1]
				before := sign * (last[n] - limit)
				for _, next := range polygon {
					after := sign * (next[n] - limit)
					if (before < 0 && after > 0) || (before > 0 && after < 0) {
						r := before / (before - after)
						var crossing [3]float64
						for k := range crossing {
							crossing[k] = last[k] + (next[k]-last[k])*r
						}
						scratch = append(scratch, crossing)
					}
					if after >= 0 {
						scratch = append(scratch, next)
					}
					last, before = next, after
				}
				polygon, scratch = scratch, polygon[:0]
			}
		}
		for _, point := range polygon {
			fraction := float32(max(0., point[0]))
			if axis == 2 {
				cap = min(cap, fraction)
			} else {
				side = min(side, fraction)
			}
		}
	}
	return side, cap
}

// Classify the localized first contact of the curved trajectory. A later
// feature on the coarse chord cannot supply the normal or the cap witness.
func (stop *knockbackHorizontalStop) firstImpact(flight KnockbackFlight, previous, end Point, startTime, endTime float64, clear bodyClear) (*movementinfo.KnockbackImpact, error) {
	coarse, hit, err := stop.sweep(previous, end)
	stop.leaving = coarse.leaving
	if err != nil || !hit {
		return nil, err
	}
	if stop.continuation || flight.Speed == 0 {
		return nil, errBodyCollision
	}
	lo, hi := startTime, endTime
	for n := 0; n < 12; n++ {
		mid := (lo + hi) / 2
		_, blocked, err := stop.sweep(previous, flight.position(mid))
		if err != nil {
			return nil, err
		}
		if blocked {
			hi = mid
		} else {
			lo = mid
		}
	}
	contact := flight.position(hi)
	first, hit, err := stop.sweep(previous, contact)
	if err != nil {
		return nil, err
	}
	if !hit || !first.wall || first.fraction <= 0 || first.fraction > 1.00001 ||
		math.Cos(flight.Bearing)*float64(first.normal.X)+math.Sin(flight.Bearing)*float64(first.normal.Y) >= 0 {
		return nil, errBodyCollision
	}
	// Keep the entire approach through the last clear instant subject to the
	// original nine body rays, including rising MAP terrain. Round the actual
	// transition down so the outgoing frame never crosses the measured wall.
	stop.leaving = first.leaving
	if err := stop.clearSegment(previous, flight.position(lo), flight.Bearing, clear); err != nil {
		return nil, err
	}
	at := time.Duration(lo * float64(time.Second)).Truncate(time.Millisecond)
	remainingApex := flight.Vertical/BodyGravity - (flight.FallAge.Seconds() + startTime)
	return &movementinfo.KnockbackImpact{AtMs: uint32(at.Milliseconds()), NormalX: first.normal.X, NormalY: first.normal.Y,
		RestartFall: first.top && contact.Z > previous.Z && remainingApex >= 0 && distance(previous, contact) <= remainingApex*flight.Speed}, nil
}

func (stop *knockbackHorizontalStop) clearSegment(from, to Point, bearing float64, clear bodyClear) error {
	if stop != nil && len(stop.leaving) > 0 && stop.clearExcept != nil {
		clear = func(a, b Point) (bool, error) { return stop.clearExcept(a, b, stop.leaving) }
	}
	return clearBodyMotionSegment(from, to, bearing, clear)
}
